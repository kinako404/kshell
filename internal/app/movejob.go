package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// 跨磁盘移动：SFTP 改名跨不了磁盘，只能拷过去再删原来的。拷贝可能很久，所以在后台做，
// 浏览器来问进度，关掉网页也不会停。先拷进目标文件夹里的临时目录，全部拷完才改成正式的
// 名字、删掉原来的；中途取消、出错、断线都只清掉临时目录。

const (
	moveRunning   = "running"
	moveFinishing = "finishing" // 已经拷完，在换名字、删原来的，不能取消了
	moveDone      = "done"
	moveFailed    = "failed"
	moveCanceled  = "canceled"

	moveKeep = 10 * time.Minute // 做完后留多久，等浏览器来看结果
)

type moveItem struct {
	from, to string
	replace  bool
}

type moveJob struct {
	ID    string   `json:"id"`
	From  []string `json:"from"`
	To    string   `json:"to"`
	State string   `json:"state"`
	Done  int64    `json:"done"`  // 字节
	Total int64    `json:"total"` // 0 = 还不知道
	Error string   `json:"error,omitempty"`

	host   int64
	items  []moveItem
	cancel context.CancelFunc
	end    time.Time
}

func (j *moveJob) over() bool { return !j.end.IsZero() }

type moveJobs struct {
	mu   sync.Mutex
	list []*moveJob
}

// of 返回一台服务器的任务，顺便清掉做完很久的。
func (m *moveJobs) of(host int64) []moveJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.list = slices.DeleteFunc(m.list, func(j *moveJob) bool { return j.over() && time.Since(j.end) > moveKeep })
	out := []moveJob{}
	for _, j := range m.list {
		if j.host == host {
			out = append(out, *j)
		}
	}
	return out
}

// busy 找出 paths 里正在被移动的一项。
func (m *moveJobs) busy(host int64, paths []string) string {
	for _, j := range m.of(host) {
		for _, p := range paths {
			if !j.over() && slices.ContainsFunc(j.From, func(f string) bool {
				return p == f || strings.HasPrefix(p, f+"/") || strings.HasPrefix(f, p+"/")
			}) {
				return p
			}
		}
	}
	return ""
}

func (m *moveJobs) update(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn()
}

func (s *Server) listMoves(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	writeJSON(w, map[string]any{"moves": s.moves.of(id)})
}

func (s *Server) cancelMove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.moves.update(func() {
		for _, j := range s.moves.list {
			if j.host == id && j.ID == r.PathValue("job") && j.State == moveRunning {
				j.cancel()
			}
		}
	})
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) startMove(host int64, to string, items []moveItem) string {
	ctx, cancel := context.WithCancel(s.ctx)
	j := &moveJob{ID: newUUID(), To: to, State: moveRunning, host: host, items: items, cancel: cancel}
	for _, it := range items {
		j.From = append(j.From, it.from)
	}
	s.moves.update(func() { s.moves.list = append(s.moves.list, j) })
	go func() {
		defer cancel()
		err := s.runMove(ctx, j)
		s.moves.update(func() {
			j.end = time.Now()
			switch {
			case err == nil:
				j.State = moveDone
			case j.State == moveRunning && ctx.Err() != nil:
				j.State = moveCanceled
			default:
				j.State, j.Error = moveFailed, err.Error()
			}
		})
		log.Printf("服务器 %d 跨磁盘移动 %s → %s：%s %s", host, someNames(j.From), to, j.State, j.Error)
	}()
	return j.ID
}

func (s *Server) runMove(ctx context.Context, j *moveJob) error {
	parts := chunkPaths(j.From)
	var total int64
	for _, p := range parts {
		n, err := s.diskUsage(ctx, j.host, p)
		if err != nil {
			return err
		}
		total += n
	}
	s.moves.update(func() { j.Total = total })

	c, release, err := s.sftpLease(ctx, j.host)
	if err != nil {
		return err
	}
	tmp := path.Join(j.To, ".kshell-move-"+j.ID)
	err = c.Mkdir(tmp)
	if err == nil {
		err = c.Chmod(tmp, 0o700)
	}
	release()
	if err != nil {
		return fmt.Errorf("目标文件夹里写不进去：%w", err)
	}
	defer func() {
		if err := s.removePaths(s.ctx, j.host, []string{tmp}); err != nil {
			log.Printf("服务器 %d 清理 %s 失败: %v", j.host, tmp, err)
		}
	}()

	watch, stop := context.WithCancel(ctx)
	defer stop()
	go s.watchMove(watch, j, tmp)
	for _, p := range parts {
		if err := s.copyInto(ctx, j.host, p, tmp); err != nil {
			return err
		}
	}
	stop()
	s.moves.update(func() {
		if err = ctx.Err(); err == nil {
			j.State, j.Done = moveFinishing, j.Total
		}
	})
	if err != nil {
		return err
	}

	if c, release, err = s.sftpLease(s.ctx, j.host); err != nil {
		return err
	}
	defer release()
	var moved []string
	for _, it := range j.items {
		rename := c.Rename
		if it.replace {
			rename = c.PosixRename
		}
		if err = rename(path.Join(tmp, path.Base(it.from)), it.to); err != nil {
			err = fmt.Errorf("%s 移动失败，目标位置可能刚出现了同名文件：%w", path.Base(it.from), err)
			if len(moved) > 0 {
				err = fmt.Errorf("已移动 %d 项，%w", len(moved), err)
			}
			break
		}
		moved = append(moved, it.from)
	}
	if rmErr := s.removePaths(s.ctx, j.host, moved); rmErr != nil {
		return errors.Join(err, fmt.Errorf("已经拷到 %s，但原来的没删干净：%w", j.To, rmErr))
	}
	return err
}

// watchMove 隔一会儿量一次临时目录有多大。文件特别多时量一次也要很久，就量得稀一些。
func (s *Server) watchMove(ctx context.Context, j *moveJob, tmp string) {
	wait := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		start := time.Now()
		n, err := s.diskUsage(ctx, j.host, []string{tmp})
		wait = max(time.Second, 5*time.Since(start))
		if err == nil {
			s.moves.update(func() {
				if j.State == moveRunning {
					j.Done = max(j.Done, min(n, j.Total))
				}
			})
		}
	}
}

// chunkPaths 把路径分成几批：一条命令的长度有上限。
func chunkPaths(paths []string) [][]string {
	var out [][]string
	size := 0
	for _, p := range paths {
		n := len(shellQuote(p)) + 1
		if len(out) == 0 || size+n > 60<<10 {
			out, size = append(out, nil), 0
		}
		out[len(out)-1] = append(out[len(out)-1], p)
		size += n
	}
	return out
}

// shScript 用 sh 执行 script，args 是它的 $1、$2……；登录 shell 可能不是 sh。
func shScript(script string, args ...string) string {
	cmd := "sh -c " + shellQuote(script) + " sh"
	for _, a := range args {
		cmd += " " + shellQuote(a)
	}
	return cmd
}

// diskUsage 量 paths 一共占多少字节。按占用的块算，稀疏文件的空洞不算。
func (s *Server) diskUsage(ctx context.Context, host int64, paths []string) (int64, error) {
	out, _, err := s.runOn(ctx, host, shScript(`for f; do du -sk -- "$f" 2>/dev/null | { read -r n _; echo "$n"; }; done`, paths...), nil)
	if err != nil {
		return 0, err
	}
	var sum int64
	for _, x := range strings.Fields(out) {
		n, _ := strconv.ParseInt(x, 10, 64)
		sum += n << 10
	}
	return sum, nil
}

func (s *Server) removePaths(ctx context.Context, host int64, paths []string) error {
	for _, p := range chunkPaths(paths) {
		_, errOut, err := s.runOn(ctx, host, shScript(`rm -rf -- "$@"`, p...), nil)
		if err != nil {
			return shellErr(errOut, err)
		}
	}
	return nil
}

func shellErr(errOut string, err error) error {
	if msg := firstLine(errOut); msg != "" {
		return errors.New(msg)
	}
	return err
}

// copyScript 把 $2… 拷进 $1。标准输入一断（取消、断线、kshell 退出）就停下并清掉 $1。
// 断线后再往标准错误写东西，sh 会被 SIGPIPE 杀掉、来不及清理，所以只有 cp 能写。
const copyScript = `export LC_ALL=C.UTF-8
t=$1; shift
exec 3<&0
cp -a -- "$@" "$t/" & p=$!
exec 2>/dev/null
{ cat <&3; kill $p; } >/dev/null 2>&1 & w=$!
wait $p; s=$?
kill $w
[ $s -gt 128 ] && rm -rf -- "$t"
exit $s`

func (s *Server) copyInto(ctx context.Context, host int64, paths []string, tmp string) error {
	sess, _, release, err := s.openSession(ctx, host)
	if err != nil {
		return err
	}
	defer release()
	defer sess.Close()
	stdin, err := sess.StdinPipe()
	if err != nil {
		return err
	}
	var errb lockedBuffer
	sess.Stderr = &errb
	if err := sess.Start(shScript(copyScript, append([]string{tmp}, paths...)...)); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		stdin.Close()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
		}
		return ctx.Err()
	}
	var exit *ssh.ExitError
	if err == nil || errors.As(err, &exit) && exit.ExitStatus() == 1 && onlyOwnership(errb.String()) {
		return nil
	}
	return shellErr(errb.String(), err)
}

// onlyOwnership：FAT 之类的磁盘存不了文件属主，cp 会因此报错，但内容都拷过去了；mv 也不当成失败。
func onlyOwnership(errOut string) bool {
	lines := strings.Split(strings.TrimSpace(errOut), "\n")
	return !slices.ContainsFunc(lines, func(l string) bool { return !strings.Contains(l, "failed to preserve ownership for ") })
}
