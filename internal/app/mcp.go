package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// 给 agent 用的 MCP 接口（Streamable HTTP，无会话，回答都是普通 JSON）：POST /mcp/{服务器编号}。
// 凭 prepareAgent 写进专属文件夹的令牌访问，一个令牌只能操作它那一台服务器。
// 给 kshell 以外的 agent 用的在 mcpopen.go。

const (
	agentRunDefault = 2 * time.Minute
	agentRunMax     = time.Hour
	agentOutHalf    = 24 << 10 // 命令输出太长时，头尾各留这么多
)

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`

	call func(s *Server, ctx context.Context, h Host, args json.RawMessage) (string, error)
}

func mcpArgs(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func mcpProp(typ, desc string) map[string]any {
	return map[string]any{"type": typ, "description": desc}
}

var mcpTools = []mcpTool{
	{
		Name:        "run",
		Description: "在服务器上执行一条 shell 命令，返回输出和退出码。按用户的设置，会在他开着的终端里执行，或者在后台执行；结果里写着是哪一种。不要依赖上一条命令留下的 cd 和变量，不要跑要交互的程序。",
		InputSchema: mcpArgs([]string{"command"}, map[string]any{
			"command": mcpProp("string", "要执行的命令，可以多行"),
			"timeout": mcpProp("integer", "最多等多少秒，默认 120，最大 3600"),
		}),
		call: (*Server).mcpRun,
	},
	{
		Name:        "terminal_read",
		Description: "读用户正开着的那个终端最近显示的内容。",
		InputSchema: mcpArgs([]string{}, map[string]any{
			"lines": mcpProp("integer", "最后多少行，默认 60，最大 1000"),
		}),
		call: (*Server).mcpTermRead,
	},
	{
		Name:        "terminal_type",
		Description: "在用户正开着的那个终端里打字，和用户自己敲键盘一样，用户看得到。主要用来演示最终结果。返回打字之后终端里新出现的内容。",
		InputSchema: mcpArgs([]string{"text"}, map[string]any{
			"text":  mcpProp("string", "要打的文字。控制键用控制字符，比如 Ctrl+C 是 \\u0003"),
			"enter": mcpProp("boolean", "打完按回车，默认 true；只想把命令摆在那里让用户自己按就填 false"),
			"wait":  mcpProp("integer", "最多等多少秒看结果，默认 5，最大 60；输出停下来就提前返回"),
		}),
		call: (*Server).mcpTermType,
	},
	{
		Name:        "upload",
		Description: "把专属文件夹里的一个文件传到服务器，已有的会被覆盖。",
		InputSchema: mcpArgs([]string{"local", "remote"}, map[string]any{
			"local":  mcpProp("string", "专属文件夹里的路径，相对路径"),
			"remote": mcpProp("string", "服务器上的完整文件路径，以 / 开头；所在目录要已经存在"),
		}),
		call: (*Server).mcpUpload,
	},
	{
		Name:        "download",
		Description: "把服务器上的一个文件取到专属文件夹，已有的会被覆盖。",
		InputSchema: mcpArgs([]string{"remote", "local"}, map[string]any{
			"remote": mcpProp("string", "服务器上的完整文件路径，以 / 开头"),
			"local":  mcpProp("string", "存到专属文件夹里的路径，相对路径"),
		}),
		call: (*Server).mcpDownload,
	},
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	id, ok := s.agentAuth(w, r)
	if !ok {
		return
	}
	h, err := s.st.Host(id)
	if err != nil || !h.Agent {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "这台服务器没有开启绑定 Agent")
		return
	}
	s.serveMCP(w, r, mcpTools, "", func(ctx context.Context, t mcpTool, args json.RawMessage) (string, error) {
		return t.call(s, ctx, h, args)
	})
}

type mcpCall func(ctx context.Context, t mcpTool, args json.RawMessage) (string, error)

func (s *Server) serveMCP(w http.ResponseWriter, r *http.Request, tools []mcpTool, instructions string, call mcpCall) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string          `json:"protocolVersion"`
			Name            string          `json:"name"`
			Arguments       json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(req.ID) == 0 { // 通知，不用回答
		w.WriteHeader(http.StatusAccepted)
		return
	}
	reply := func(key string, v any) {
		writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, key: v})
	}
	switch req.Method {
	case "initialize":
		v := req.Params.ProtocolVersion
		if v != "2025-11-25" && v != "2025-03-26" && v != "2024-11-05" {
			v = "2025-06-18"
		}
		res := map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": "kshell", "version": "1"},
		}
		if instructions != "" {
			res["instructions"] = instructions
		}
		reply("result", res)
	case "ping":
		reply("result", map[string]any{})
	case "tools/list":
		reply("result", map[string]any{"tools": tools})
	case "tools/call":
		for _, t := range tools {
			if t.Name != req.Params.Name {
				continue
			}
			text, err := call(r.Context(), t, req.Params.Arguments)
			if err != nil {
				text = strings.TrimSpace(text + "\n" + err.Error())
			}
			reply("result", map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": err != nil})
			return
		}
		reply("error", map[string]any{"code": -32602, "message": "没有这个工具：" + req.Params.Name})
	default:
		reply("error", map[string]any{"code": -32601, "message": "不支持 " + req.Method})
	}
}

// capBuffer 只留输出的开头和结尾，命令刷屏时也不会把内存吃光。
type capBuffer struct {
	mu         sync.Mutex
	head, tail []byte
	total      int
}

func (b *capBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.total += n
	k := min(n, agentOutHalf-len(b.head))
	b.head = append(b.head, p[:k]...)
	b.tail = append(b.tail, p[k:]...)
	if len(b.tail) > 2*agentOutHalf {
		b.tail = append([]byte(nil), b.tail[len(b.tail)-agentOutHalf:]...)
	}
	return n, nil
}

func (b *capBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	tail := b.tail[max(0, len(b.tail)-agentOutHalf):]
	out := string(b.head)
	if gap := b.total - len(b.head) - len(tail); gap > 0 {
		out += fmt.Sprintf("\n……（中间省略 %d 字节）……\n", gap)
	}
	return strings.ToValidUTF8(out+string(tail), "?")
}

func (s *Server) mcpRun(ctx context.Context, h Host, raw json.RawMessage) (string, error) {
	var a struct {
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.Command) == "" {
		return "", errors.New("command 要填命令")
	}
	limit := agentRunDefault
	if a.Timeout > 0 {
		limit = min(time.Duration(a.Timeout)*time.Second, agentRunMax)
	}
	p, err := s.prefs()
	if err != nil {
		return "", err
	}
	if !p.AgentTerminal {
		return s.runInBack(ctx, h, a.Command, limit)
	}
	text, err := s.runInTerm(ctx, h, a.Command, limit)
	var no errNoTerm
	if !errors.As(err, &no) {
		return text, err
	}
	text, err = s.runInBack(ctx, h, a.Command, limit)
	return text + "\n[" + no.why + "，所以这条在后台执行，用户没有看到]", err
}

func (s *Server) runInBack(ctx context.Context, h Host, command string, limit time.Duration) (string, error) {
	log.Printf("服务器 %d agent 执行：%s", h.ID, truncRunes(firstLine(command), 200))
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	sess, _, release, err := s.openSession(ctx, h.ID)
	if err != nil {
		return "", err
	}
	defer release()
	defer sess.Close()
	var out capBuffer
	sess.Stdout, sess.Stderr = &out, &out
	start := time.Now()
	done := make(chan error, 1)
	// 命令从标准输入送过去：写在命令行里的话，pkill -f 会匹配到这条命令自己
	sess.Stdin = strings.NewReader(command)
	go func() { done <- sess.Run(`c=$(cat); eval "$c" </dev/null`) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		return out.String(), fmt.Errorf("[%d 秒没执行完，已停止等待；命令可能还在服务器上跑]", int(time.Since(start).Seconds()))
	}
	text := strings.TrimRight(out.String(), "\n")
	var ee *ssh.ExitError
	switch {
	case err == nil:
		return strings.TrimLeft(text+"\n[退出码 0]", "\n"), nil
	case errors.As(err, &ee):
		return strings.TrimLeft(fmt.Sprintf("%s\n[退出码 %d]", text, ee.ExitStatus()), "\n"), nil
	}
	return text, fmt.Errorf("SSH 出错：%v", err)
}

// userTerm 找用户最近在用的那个终端。
func (s *Server) userTerm(hostID int64) (*termSession, error) {
	s.tm.mu.Lock()
	defer s.tm.mu.Unlock()
	var best *termSession
	for _, ts := range s.tm.sessions {
		if !ts.agent && ts.hostID == hostID && (best == nil || ts.used.Load() > best.used.Load()) {
			best = ts
		}
	}
	if best == nil {
		return nil, errors.New("用户现在没有打开这台服务器的终端，请他先在 kshell 里连接")
	}
	return best, nil
}

// since 返回第 from 个字节之后的输出，以及现在一共输出过多少字节。
func (ts *termSession) since(from int64) ([]byte, int64) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	n := min(max(ts.total-from, 0), int64(len(ts.buf)))
	return append([]byte(nil), ts.buf[int64(len(ts.buf))-n:]...), ts.total
}

func (ts *termSession) mode(n int) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if n == 1049 {
		return ts.modes.alt()
	}
	return ts.modes.modes[n]
}

func (ts *termSession) fullScreenNote() string {
	if ts.mode(1049) {
		return "[终端里正开着全屏程序，下面的文字可能是乱的]\n"
	}
	return ""
}

func (s *Server) mcpTermRead(_ context.Context, h Host, raw json.RawMessage) (string, error) {
	var a struct {
		Lines int `json:"lines"`
	}
	_ = json.Unmarshal(raw, &a)
	if a.Lines <= 0 {
		a.Lines = 60
	}
	ts, err := s.userTerm(h.ID)
	if err != nil {
		return "", err
	}
	_, total := ts.since(0)
	b, _ := ts.since(max(0, total-256<<10))
	lines := strings.Split(plainText(b), "\n")
	return ts.fullScreenNote() + strings.Join(lines[max(0, len(lines)-min(a.Lines, 1000)):], "\n"), nil
}

func (s *Server) mcpTermType(ctx context.Context, h Host, raw json.RawMessage) (string, error) {
	a := struct {
		Text  string `json:"text"`
		Enter bool   `json:"enter"`
		Wait  int    `json:"wait"`
	}{Enter: true, Wait: 5}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", errors.New("参数不对：" + err.Error())
	}
	ts, err := s.userTerm(h.ID)
	if err != nil {
		return "", err
	}
	text := strings.TrimRight(strings.ReplaceAll(a.Text, "\r\n", "\n"), "\n")
	if strings.Contains(text, "\n") && ts.mode(2004) {
		// 多行当成一次粘贴，shell 不会每行都立刻执行
		text = "\x1b[200~" + strings.ReplaceAll(text, "\x1b[201~", "") + "\x1b[201~"
	} else {
		text = strings.ReplaceAll(text, "\n", "\r")
	}
	if a.Enter {
		text += "\r"
	}
	log.Printf("服务器 %d agent 在终端打字：%q", h.ID, truncRunes(a.Text, 200))
	_, from := ts.since(0)
	if err := ts.write([]byte(text)); err != nil {
		return "", errors.New("终端已经断开")
	}
	deadline := time.Now().Add(time.Duration(min(max(a.Wait, 1), 60)) * time.Second)
	last, quiet := from, time.Now()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		_, now := ts.since(0)
		if now != last {
			last, quiet = now, time.Now()
		} else if now > from && time.Since(quiet) > time.Second {
			break
		}
	}
	b, _ := ts.since(from)
	b = b[max(0, len(b)-2*agentOutHalf):]
	return ts.fullScreenNote() + "[终端里新出现的内容]\n" + plainText(b), nil
}

// agentFile 打开专属文件夹，并把 agent 给的路径变成里面的相对路径；os.Root 保证出不去。
func (s *Server) agentFile(h Host, p string) (*os.Root, string, error) {
	s.agentMu.Lock()
	dir, err := s.agentDir(&h)
	s.agentMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	if filepath.IsAbs(p) {
		if p, err = filepath.Rel(dir, p); err != nil {
			return nil, "", err
		}
	}
	if !filepath.IsLocal(p) {
		return nil, "", errors.New("local 只能是专属文件夹里的文件")
	}
	root, err := os.OpenRoot(dir)
	return root, p, err
}

type mcpCopyArgs struct {
	Local  string `json:"local"`
	Remote string `json:"remote"`
}

func (s *Server) mcpUpload(ctx context.Context, h Host, raw json.RawMessage) (string, error) {
	var a mcpCopyArgs
	_ = json.Unmarshal(raw, &a)
	dest, err := cleanRemote(a.Remote)
	if err != nil {
		return "", err
	}
	root, local, err := s.agentFile(h, a.Local)
	if err != nil {
		return "", err
	}
	defer root.Close()
	src, err := root.Open(local)
	if err != nil {
		return "", err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("只能传单个文件；文件夹先打包")
	}
	c, release, err := s.sftpLease(ctx, h.ID)
	if err != nil {
		return "", err
	}
	defer release()
	mode := os.FileMode(0o644)
	if info.Mode()&0o100 != 0 {
		mode = 0o755
	}
	return s.putFile(c, h.ID, dest, src, mode)
}

// putFile 先写到旁边的临时文件，写完再换上去；mode 是新文件的权限，已有的文件保持原来的。
func (s *Server) putFile(c *sftp.Client, hostID int64, dest string, src io.Reader, mode os.FileMode) (string, error) {
	if old, err := c.Stat(dest); err == nil {
		if old.IsDir() {
			return "", errors.New("remote 是个目录，要写上文件名")
		}
		mode = old.Mode().Perm()
	}
	tmp := dest + ".kshell-upload"
	f, err := c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return "", fmt.Errorf("服务器上写不了 %s：%v", dest, err)
	}
	n, err := io.Copy(f, src)
	if err = errors.Join(err, f.Close()); err == nil {
		err = c.Chmod(tmp, mode)
	}
	if err == nil {
		err = c.PosixRename(tmp, dest)
	}
	if err != nil {
		_ = c.Remove(tmp)
		return "", fmt.Errorf("上传失败：%v", err)
	}
	log.Printf("服务器 %d agent 上传 %s（%d 字节）", hostID, dest, n)
	return fmt.Sprintf("已上传到 %s，%d 字节，权限 %o", dest, n, mode), nil
}

func (s *Server) mcpDownload(ctx context.Context, h Host, raw json.RawMessage) (string, error) {
	var a mcpCopyArgs
	_ = json.Unmarshal(raw, &a)
	from, err := cleanRemote(a.Remote)
	if err != nil {
		return "", err
	}
	root, local, err := s.agentFile(h, a.Local)
	if err != nil {
		return "", err
	}
	defer root.Close()
	c, release, err := s.sftpLease(ctx, h.ID)
	if err != nil {
		return "", err
	}
	defer release()
	info, err := c.Stat(from)
	if err != nil {
		return "", fmt.Errorf("服务器上读不了 %s：%v", from, err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("只能取单个文件；文件夹先打包")
	}
	src, err := c.Open(from)
	if err != nil {
		return "", fmt.Errorf("服务器上读不了 %s：%v", from, err)
	}
	defer src.Close()
	if err := root.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		return "", err
	}
	f, err := root.Create(local)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, src)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("下载失败：%v", err)
	}
	return fmt.Sprintf("已存到 %s，%d 字节", local, n), nil
}

// plainText 把终端输出变成人看到的文字：去掉颜色和控制序列，按退格、回车、行内光标移动
// 改写当前行（命令行编辑、进度条都靠这些）。不认识跨行移动，全屏程序的画面还原不了。
func plainText(b []byte) string {
	var out []string
	var line []rune
	col := 0
	put := func(r rune) {
		for len(line) <= col {
			line = append(line, ' ')
		}
		line[col] = r
		col++
	}
	rs := []rune(strings.ToValidUTF8(string(b), ""))
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; {
		case r == '\n':
			out = append(out, strings.TrimRight(string(line), " "))
			line, col = nil, 0
		case r == '\r':
			col = 0
		case r == '\b':
			col = max(0, col-1)
		case r == '\t':
			for put(' '); col%8 != 0; {
				put(' ')
			}
		case r == 0x1b && i+1 < len(rs):
			i++
			switch rs[i] {
			case '[':
				n, first := 0, true
				for i++; i < len(rs) && (rs[i] < 0x40 || rs[i] > 0x7e); i++ {
					if rs[i] >= '0' && rs[i] <= '9' && first {
						n = min(n*10+int(rs[i]-'0'), 1000)
					} else {
						first = false
					}
				}
				if i >= len(rs) {
					break
				}
				k := max(n, 1)
				switch rs[i] {
				case 'C':
					col += k
				case 'D':
					col = max(0, col-k)
				case 'G':
					col = k - 1
				case 'K':
					if n == 0 && col < len(line) {
						line = line[:col]
					} else if n == 2 {
						line = nil
					}
				case 'P':
					if col < len(line) {
						line = append(line[:col], line[min(len(line), col+k):]...)
					}
				case '@':
					if col < len(line) {
						line = append(line[:col], append([]rune(strings.Repeat(" ", k)), line[col:]...)...)
					}
				}
			case ']', 'P', 'X', '^', '_':
				for i++; i < len(rs) && rs[i] != 0x07; i++ {
					if rs[i] == 0x1b && i+1 < len(rs) && rs[i+1] == '\\' {
						i++
						break
					}
				}
			case '(', ')', '*', '+', '#', '%':
				i++
			}
		case r >= 0x20 && r != 0x7f:
			put(r)
		}
	}
	return strings.Join(append(out, strings.TrimRight(string(line), " ")), "\n")
}
