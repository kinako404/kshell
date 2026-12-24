package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 在用户开着的终端里执行 agent 的命令，用户看得到全过程，agent 照样拿到输出和退出码。
//
// 要执行的内容先经另一条 SSH 通道写进服务器上的临时文件，再往终端里打一行很短的调用。那一行
// 和它的回显由 tap 截住；脚本自己把命令显示出来，像是敲进去的一样，然后在子 shell 里执行，
// 所以 cd、set、exit 都不影响用户的 shell。开始、结束时各输出一个终端不显示的标记（OSC 7777，
// 带一次性的编号）。不靠 shell 的提示符设置和行编辑器，bash（包括装了 ble.sh 的）、zsh、sh 都行。
//
// 终端用不了（没开、在跑别的、已经切到别的机器或用户……）时返回 errNoTerm，由调用者改在后台执行。

type errNoTerm struct{ why string }

func (e errNoTerm) Error() string { return e.why }

const (
	termPrepWait   = 8 * time.Second // 等终端开始执行
	termAltWait    = 2 * time.Second // 全屏程序开了这么久，就先回去告诉 agent
	termPromptWait = 1500 * time.Millisecond
)

type termRun struct {
	mark    []byte // 标记的开头
	prep    bool   // 正在打调用的那一行，输出先扣着
	started bool
	ended   bool
	held    []byte // 准备时扣下的
	pend    []byte // 可能是半个标记，留着和后面的一起认
	out     capBuffer
	code    int
	left    bool        // 等它的人已经走了，比如超时
	event   chan string // R 准备好了，X 不能用，D 命令结束
}

// tap 从终端输出里认标记，返回该给用户看的部分。调用时拿着 ts.mu。
func (ts *termSession) tap(chunk []byte) []byte {
	r := ts.run
	if r == nil {
		return chunk
	}
	show := chunk
	data := append(r.pend, chunk...)
	r.pend = nil
	if r.prep {
		show = nil
	}
	for {
		i := bytes.Index(data, r.mark)
		end := -1
		if i >= 0 {
			end = bytes.IndexByte(data[i:], 0x07)
		}
		if end < 0 {
			break
		}
		kind := string(data[i+len(r.mark) : i+end])
		before, rest := data[:i], data[i+end+1:]
		data = rest
		switch {
		case r.prep && (kind == "R" || kind == "X"):
			r.prep, r.held = false, nil
			show = append([]byte(nil), rest...)
			r.event <- kind
			if kind == "X" {
				ts.run = nil
				// 新提示符盖掉原来那个，看起来什么都没发生
				return append([]byte("\r\x1b[K"), show...)
			}
		case kind == "C" && !r.started:
			r.started = true
		case strings.HasPrefix(kind, "D;"):
			if r.started {
				r.out.Write(before)
			}
			r.code, _ = strconv.Atoi(kind[2:])
			r.ended, ts.run = true, nil
			r.event <- "D"
			return show
		}
	}
	// 结尾可能是被切断的标记
	keep := 0
	if i := bytes.LastIndexByte(data, 0x1b); i >= 0 {
		if t := data[i:]; bytes.HasPrefix(t, r.mark) || bytes.HasPrefix(r.mark, t) {
			keep = len(t)
		}
	}
	if r.started {
		r.out.Write(data[:len(data)-keep])
	}
	if r.prep {
		r.held = append(r.held, chunk...)
	}
	r.pend = append([]byte(nil), data[len(data)-keep:]...)
	return show
}

// release 放弃准备，把扣下的输出还给用户看。
func (ts *termSession) release(r *termRun) {
	ts.mu.Lock()
	var held []byte
	if ts.run == r && r.prep {
		ts.run, held = nil, r.held
	}
	ts.mu.Unlock()
	if len(held) > 0 {
		ts.output(held)
	}
}

// 提示符结尾；只认常见的，认错了会把命令打进别的程序里
var promptEnd = regexp.MustCompile(`[#$❯➜]$`)

var tempName = regexp.MustCompile(`^/[\w./-]+$`)

// termScript 是在终端里执行的脚本，前面会再加上删掉自己和设置 __ks_u（登录用户）的两行。
func termScript(key, command string) string {
	return strings.ReplaceAll(`if [ "$(id -u)" = "$__ks_u" ]; then
__ks_c=`+shellQuote(command)+`
if [ -n "$BASH_VERSION" ]; then history -s -- "$__ks_c"; elif [ -n "$ZSH_VERSION" ]; then print -rs -- "$__ks_c"; fi
__ks_t=$(trap -p INT 2>/dev/null)
trap : INT
printf '\033]7777;KEY;R\007%s\n\033]7777;KEY;C\007' "$__ks_c"
(trap - INT; unalias -a 2>/dev/null; export PAGER=cat SYSTEMD_PAGER=cat GIT_PAGER=cat; unset __ks_t __ks_u; eval "$__ks_c")
__ks_r=$?
[ "$__ks_r" != 130 ] || echo
printf '\033]7777;KEY;D;%s\007' "$__ks_r"
trap - INT
[ -z "$__ks_t" ] || eval "$__ks_t"
unset __ks_c __ks_t __ks_r
else
printf '\033]7777;KEY;X\007'
fi
unset __ks_u
`, "KEY", key)
}

// putScript 把脚本写进服务器上只有登录用户能读的临时文件。
func (s *Server) putScript(ctx context.Context, hostID int64, script string) (string, error) {
	out, _, err := s.runOn(ctx, hostID, `umask 077; f=$(mktemp "${TMPDIR:-/tmp}/.ks.XXXXXXXX") && { printf 'rm -f %s\n__ks_u=%s\n' "$f" "$(id -u)"; cat; } > "$f" && echo "$f"`, []byte(script))
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(out)
	if !tempName.MatchString(name) {
		return "", errors.New("临时文件名不对")
	}
	return name, nil
}

// atPrompt 看终端是不是停在提示符上。拿着 ts.mu 调用。
func (ts *termSession) atPrompt() bool {
	tail := plainText(ts.buf[max(0, len(ts.buf)-4096):])
	return !ts.done && !ts.modes.alt() && promptEnd.MatchString(strings.TrimRight(tail, " \n"))
}

// claim 占住终端准备执行。占不了时说明原因，wait 表示前面排着另一条，等它完。
func (ts *termSession) claim(r *termRun) (why string, wait bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	switch {
	case ts.done:
		return "终端已经关闭", false
	case ts.run != nil:
		return "终端里上一条命令还没结束", !ts.run.left
	case ts.modes.alt():
		return "终端里正开着全屏程序", false
	case ts.noRun:
		return "终端里的 shell 不支持", false
	case !ts.atPrompt():
		return "终端里正在跑别的程序，或者用户正在输入", false
	}
	ts.run = r
	return "", false
}

func (s *Server) runInTerm(ctx context.Context, h Host, command string, limit time.Duration) (string, error) {
	ts, err := s.userTerm(h.ID)
	if err != nil {
		return "", errNoTerm{"用户没有开着这台服务器的终端"}
	}
	command = strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n"))
	if strings.ContainsFunc(command, func(c rune) bool { return (c < 0x20 && c != '\n' && c != '\t') || c == 0x7f }) {
		return "", errNoTerm{"命令里有控制字符，不能在终端里显示"}
	}
	key := newUUID()[:8]
	r := &termRun{mark: []byte("\x1b]7777;" + key + ";"), event: make(chan string, 4)}
	for begin := time.Now(); ; {
		why, wait := ts.claim(r)
		if why == "" {
			break
		}
		// 前一条是 agent 同时发来的就排队；刚结束的话提示符可能还没出来，等一下
		if !wait && time.Since(begin) > termPromptWait {
			return "", errNoTerm{why}
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if wait {
			begin = time.Now()
		}
	}
	defer func() {
		ts.mu.Lock()
		r.left = true
		ts.mu.Unlock()
	}()
	if err := s.startInTerm(ctx, ts, r, termScript(key, command)); err != nil {
		return "", err
	}
	log.Printf("服务器 %d agent 在终端执行：%s", h.ID, truncRunes(firstLine(command), 200))
	return ts.waitRun(ctx, r, limit)
}

// startInTerm 让终端执行脚本，等到它真的开始。没开始的话保证它之后也不会再执行。
func (s *Server) startInTerm(ctx context.Context, ts *termSession, r *termRun, script string) error {
	drop := func() {
		ts.mu.Lock()
		if ts.run == r {
			ts.run = nil
		}
		ts.mu.Unlock()
	}
	name, err := s.putScript(ctx, ts.hostID, script)
	if err != nil {
		drop()
		return errNoTerm{"服务器上写不了临时文件"}
	}
	remove := func() {
		ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		defer cancel()
		if _, _, err := s.runOn(ctx, ts.hostID, "rm -f "+name, nil); err != nil {
			log.Printf("服务器 %d 删临时文件 %s 失败: %v", ts.hostID, name, err)
		}
	}
	ts.mu.Lock()
	ok := ts.atPrompt()
	r.prep = ok
	ts.mu.Unlock()
	if !ok {
		drop()
		remove()
		return errNoTerm{"用户正在终端里输入"}
	}
	line := fmt.Sprintf(` [ -r %[1]s ] && . %[1]s || printf '\033]7777;%[2]s;X\007'`, name, r.mark[len("\x1b]7777;"):len(r.mark)-1])
	if err := ts.write([]byte(line + "\r")); err != nil {
		drop()
		return errNoTerm{"终端已经断开"}
	}
	check := func(ev string) error {
		if ev == "X" {
			remove()
			return errNoTerm{"终端里现在是别的机器或别的用户"}
		}
		return nil
	}
	timeout := time.After(termPrepWait)
	select {
	case ev := <-r.event:
		return check(ev)
	case <-timeout:
	case <-ctx.Done():
	}
	remove() // 先删掉，免得它过一会儿又执行起来
	select {
	case ev := <-r.event:
		return check(ev)
	case <-time.After(500 * time.Millisecond):
	}
	ts.release(r)
	if err := ctx.Err(); err != nil {
		return err
	}
	ts.mu.Lock()
	ts.noRun = true
	ts.mu.Unlock()
	return errNoTerm{"终端里的 shell 不支持"}
}

func (ts *termSession) waitRun(ctx context.Context, r *termRun, limit time.Duration) (string, error) {
	begin := time.Now()
	text := func() string {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		return strings.Trim(plainText([]byte(r.out.String())), "\n")
	}
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	altAt := time.Time{}
	for {
		select {
		case ev := <-r.event:
			if ev != "D" {
				continue
			}
			note := ""
			if r.code == 130 {
				note = "，可能是用户按了 Ctrl+C"
			}
			return strings.TrimLeft(fmt.Sprintf("%s\n[退出码 %d%s；在用户的终端里执行]", text(), r.code, note), "\n"), nil
		case <-ctx.Done():
			return "", ctx.Err()
		case <-tick.C:
		}
		ts.mu.Lock()
		done, alt, ended := ts.done, ts.modes.alt(), r.ended
		ts.mu.Unlock()
		switch {
		case ended:
			continue
		case done:
			return text(), errors.New("终端关闭了，不知道命令执行完没有")
		case time.Since(begin) > limit:
			return text(), fmt.Errorf("[%d 秒还没执行完，命令仍在用户的终端里跑；用 terminal_read 看后面的输出]", int(limit.Seconds()))
		}
		if !alt {
			altAt = time.Time{}
		} else if altAt.IsZero() {
			altAt = time.Now()
		} else if time.Since(altAt) > termAltWait {
			return "", errors.New("命令在终端里打开了全屏程序，还开着；用 terminal_read 看，用 terminal_type 操作或退出它")
		}
	}
}
