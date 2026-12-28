package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

// 网页终端。终端会话（服务器上一个带 PTY 的 shell）由kshell持有，不跟着网页走：浏览器刷新、
// 断网、关掉页面，shell 和里面跑着的程序都还在；再打开终端页（换台电脑也一样）会把还活着
// 的会话列出来接回去，并回放最近的输出。会话在这些时候结束：shell 自己退出、用户关掉标签
// （DELETE）、服务器没了、kshell重启（会话只在内存里），或者 7 天没有任何浏览器连着。
//
// 浏览器用 WebSocket 连 /api/term/{id}/ws[?session=会话号]：带着还活着的会话号就接回那个
// 会话，否则新开一个。二进制帧是键盘输入 / 终端输出；文本帧是控制消息：浏览器发改大小
// {"type":"resize","cols":..,"rows":..}，用户切到或者操作这个标签时发 {"type":"use"}；服务端开头发 {"type":"ready","session":..,"resumed":..}
// （紧跟着一帧回放），每 3 秒发一次kshell到服务器的 SSH 往返延迟 {"type":"latency","ms":..}，
// shell 结束时发 {"type":"exit","msg":..} 再关连接（lost = SSH 断了，浏览器会自动重连）。一个会话可以同时接几个浏览器。

const (
	termReplay     = 1 << 20 // 每个会话留多少输出，接回时回放
	termDetachKeep = 7 * 24 * time.Hour
	termMax        = 24
)

// termProc 是会话背后的程序：服务器上的 shell，或者本机的 omp（agent.go）。
type termProc interface {
	WindowChange(rows, cols int) error
	Close() error
}

type termMsg struct {
	Type    string  `json:"type"`
	Cols    int     `json:"cols,omitempty"`
	Rows    int     `json:"rows,omitempty"`
	Msg     string  `json:"msg,omitempty"`
	Ms      float64 `json:"ms,omitempty"`
	Session string  `json:"session,omitempty"`
	Resumed bool    `json:"resumed,omitempty"`
	Via     string  `json:"via,omitempty"`    // 经过的跳板
	Region  string  `json:"region,omitempty"` // 傻瓜跳板查到的国家
	Dir     string  `json:"dir,omitempty"`    // agent 的专属文件夹
	Convo   string  `json:"convo,omitempty"`  // agent 的对话编号
	Lost    bool    `json:"lost,omitempty"`   // 是连接断了，不是 shell 自己退出
	Fatal   bool    `json:"fatal,omitempty"`  // 重试也没用
}

func clampDim(v string, def, lo, hi int) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return max(lo, min(hi, n))
}

// termCheck 在网页终端连不上时由前端调用（普通 HTTP，不走 WebSocket）：
// 试一下kshell到服务器的 SSH，好区分是 SSH 的问题还是 CDN / 反代拦了 WebSocket。
func (s *Server) termCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if _, _, err := s.runOn(ctx, id, "true", nil); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "ms": float64(time.Since(start).Microseconds()) / 1000})
}

// modeTracker 从输出里认 ESC[?…h / ESC[?…l，记下终端各个模式现在是开是关（备用屏、
// 鼠标跟踪、隐藏光标这些）。回放被截短时，开头那些切换模式的序列已经不在了，要靠它补上。
type modeTracker struct {
	state  int // 0 普通，1 见到 ESC，2 见到 ESC[，3 在 ESC[? 的参数里
	params []byte
	modes  map[int]bool
}

func (m *modeTracker) feed(b []byte) {
	for _, ch := range b {
		switch {
		case ch == 0x1b:
			m.state = 1
		case m.state == 1 && ch == '[':
			m.state = 2
		case m.state == 2 && ch == '?':
			m.state, m.params = 3, m.params[:0]
		case m.state == 3 && (ch >= '0' && ch <= '9' || ch == ';') && len(m.params) < 64:
			m.params = append(m.params, ch)
		case m.state == 3 && (ch == 'h' || ch == 'l'):
			if m.modes == nil {
				m.modes = map[int]bool{}
			}
			n, have := 0, false
			for _, p := range append(m.params, ';') {
				if p != ';' {
					n, have = n*10+int(p-'0'), true
					continue
				}
				if _, known := m.modes[n]; have && n < 10000 && (known || len(m.modes) < 64) {
					m.modes[n] = ch == 'h'
				}
				n, have = 0, false
			}
			m.state = 0
		default:
			m.state = 0
		}
	}
}

// alt 报告现在是不是在备用屏（vim、htop、nvtop 这类全屏程序）。
func (m *modeTracker) alt() bool {
	return m.modes[1049] || m.modes[1047] || m.modes[47]
}

// prefix 是把一个刚重置过的终端调到现在这些模式的序列；先进备用屏，再设别的。
func (m *modeTracker) prefix() []byte {
	nums := make([]int, 0, len(m.modes))
	for n := range m.modes {
		if n != 3 { // 132 列模式会清屏改宽度，不重放
			nums = append(nums, n)
		}
	}
	isAlt := func(n int) bool { return n == 1049 || n == 1047 || n == 47 }
	sort.Slice(nums, func(i, j int) bool {
		if isAlt(nums[i]) != isAlt(nums[j]) {
			return isAlt(nums[i])
		}
		return nums[i] < nums[j]
	})
	var out []byte
	for _, n := range nums {
		c := byte('l')
		if m.modes[n] {
			c = 'h'
		}
		out = append(out, fmt.Sprintf("\x1b[?%d%c", n, c)...)
	}
	return out
}

type termOut struct {
	data []byte
	ctl  *termMsg
}

// termClient 是接在会话上的一个浏览器连接。
type termClient struct {
	ch   chan termOut
	gone chan struct{}
	once sync.Once
}

func (c *termClient) drop() { c.once.Do(func() { close(c.gone) }) }

// send 把输出交给这个浏览器。它来不及收时等一等（shell 的输出因此慢下来，和直接连着时
// 一样）；15 秒还塞不进去就断开它，免得一个卡住的页面拖住别的。
func (c *termClient) send(o termOut) {
	select {
	case c.ch <- o:
		return
	case <-c.gone:
		return
	default:
	}
	t := time.NewTimer(15 * time.Second)
	defer t.Stop()
	select {
	case c.ch <- o:
	case <-c.gone:
	case <-t.C:
		c.drop()
	}
}

type termSession struct {
	id      string
	hostID  int64
	created time.Time
	agent   bool // 本机的 omp；conn 是 nil
	dir     string
	inst    string // 这个 omp 进程的编号，它来联系时靠这个认
	convo   string // 正开着的对话，在 omp 里 /new 会变；归 termManager.mu 管
	online  atomic.Bool
	busy    atomic.Bool
	batch   atomic.Bool // 为群发开的
	sess    termProc
	conn    *sshConn
	inMu    sync.Mutex
	stdin   io.Writer
	used    atomic.Int64 // 用户最后一次用它的时间，agent 往最近在用的那个终端里打字

	mu       sync.Mutex
	buf      []byte // 最近的输出
	total    int64  // 一共输出过多少字节
	modes    modeTracker
	clients  map[*termClient]struct{}
	rows     int
	cols     int
	done     bool
	detached time.Time // 最后一个浏览器断开的时间；有人连着时是零值
	why      string    // 是kshell主动关的话，记下原因
	run      *termRun  // agent 正在里面执行的命令（termrun.go）
	noRun    bool      // 试过了，这个 shell 不支持
}

// kill 结束会话：关掉 SSH 通道，shell 和里面的前台程序会收到挂断信号。
func (ts *termSession) kill(why string) {
	ts.mu.Lock()
	if ts.why == "" {
		ts.why = why
	}
	ts.mu.Unlock()
	ts.sess.Close()
}

type termManager struct {
	mu       sync.Mutex
	sessions map[string]*termSession
	opening  map[int64]int // 各台服务器正在开的终端数
	reaper   sync.Once
}

func (s *Server) termGet(sid string, hostID int64) *termSession {
	s.tm.mu.Lock()
	defer s.tm.mu.Unlock()
	if ts := s.tm.sessions[sid]; ts != nil && ts.hostID == hostID && !ts.agent {
		return ts
	}
	return nil
}

// markOpening 记下正在给服务器开终端，返回的函数在开完（或开不成）时调用。拿着 tm.mu 调用。
func (tm *termManager) markOpening(hostID int64) func() {
	if tm.opening == nil {
		tm.opening = map[int64]int{}
	}
	tm.opening[hostID]++
	return func() {
		tm.mu.Lock()
		defer tm.mu.Unlock()
		if tm.opening[hostID]--; tm.opening[hostID] == 0 {
			delete(tm.opening, hostID)
		}
	}
}

// ensureTerm 保证服务器至少开着一个终端，返回新开的；本来就有、或者别处正好在开时返回 nil。
func (s *Server) ensureTerm(hostID int64) (*termSession, error) {
	for {
		s.tm.mu.Lock()
		have := false
		for _, ts := range s.tm.sessions {
			have = have || !ts.agent && ts.hostID == hostID
		}
		if have {
			s.tm.mu.Unlock()
			return nil, nil
		}
		if s.tm.opening[hostID] == 0 {
			opened := s.tm.markOpening(hostID)
			s.tm.mu.Unlock()
			defer opened()
			return s.termNew(hostID, 40, 140)
		}
		s.tm.mu.Unlock()
		select {
		case <-time.After(100 * time.Millisecond):
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
	}
}

// termNew 在服务器上开一个带 PTY 的 shell，并开始把它的输出收进会话。
func (s *Server) termNew(hostID int64, rows, cols int) (*termSession, error) {
	s.tm.mu.Lock()
	n := 0
	for _, ts := range s.tm.sessions {
		if !ts.agent {
			n++
		}
	}
	opened := s.tm.markOpening(hostID)
	s.tm.mu.Unlock()
	defer opened()
	if n >= termMax {
		return nil, fmt.Errorf("已经开着 %d 个终端了，先关掉几个不用的标签", n)
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
	defer cancel()
	sess, conn, release, err := s.openSession(ctx, hostID)
	if err != nil {
		return nil, err
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200}
	if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		sess.Close()
		release()
		return nil, errors.New("申请终端失败：" + err.Error())
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		release()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		release()
		return nil, err
	}
	sess.Stderr = nil
	if err := sess.Shell(); err != nil {
		sess.Close()
		release()
		return nil, errors.New("启动 shell 失败：" + err.Error())
	}
	ts := &termSession{hostID: hostID, sess: sess, conn: conn, stdin: stdin, rows: rows, cols: cols}
	if err := s.termRun(ts, stdout, sess.Wait, release); err != nil {
		sess.Close()
		release()
		return nil, err
	}
	log.Printf("服务器 %d 打开终端（%dx%d）", hostID, cols, rows)
	return ts, nil
}

// termRun 登记会话，开始收程序的输出；程序结束后告诉浏览器并收尾。
func (s *Server) termRun(ts *termSession, stdout io.Reader, wait func() error, release func()) error {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	ts.id, ts.created, ts.detached = hex.EncodeToString(id), time.Now(), time.Now()
	ts.clients = map[*termClient]struct{}{}
	ts.used.Store(ts.created.UnixNano())
	what := "终端"
	if ts.agent {
		what = "omp "
	}
	s.tm.mu.Lock()
	if s.tm.sessions == nil {
		s.tm.sessions = map[string]*termSession{}
	}
	s.tm.sessions[ts.id] = ts
	s.tm.mu.Unlock()
	s.tm.reaper.Do(func() { go s.termReap() })

	// 服务器 → 会话 → 接着的浏览器
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				ts.output(append([]byte(nil), buf[:n]...))
			}
			if err != nil {
				return
			}
		}
	}()
	// shell 退出（exit、被关掉、服务器断开）：等输出收完，把原因告诉浏览器再收尾。
	go func() {
		err := wait()
		select {
		case <-outDone:
		case <-time.After(2 * time.Second):
		}
		msg, lost := what+"已退出", false
		if err != nil && err != io.EOF {
			var remote *ssh.ExitError
			var local *exec.ExitError
			if errors.As(err, &remote) {
				msg = fmt.Sprintf("%s已退出（代码 %d）", what, remote.ExitStatus())
			} else if errors.As(err, &local) {
				msg = fmt.Sprintf("%s已退出（%s）", what, local)
			} else {
				msg, lost = "SSH 连接断开", true
			}
		}
		s.tm.mu.Lock()
		delete(s.tm.sessions, ts.id)
		s.tm.mu.Unlock()
		if ts.agent {
			s.batches.gone(ts)
		}
		ts.mu.Lock()
		ts.done = true
		if ts.why != "" {
			msg, lost = ts.why, false
		}
		clients := ts.clientList()
		ts.mu.Unlock()
		for _, c := range clients {
			c.send(termOut{ctl: &termMsg{Type: "exit", Msg: msg, Lost: lost}})
		}
		ts.sess.Close()
		release()
		log.Printf("服务器 %d 会话结束（%s）", ts.hostID, msg)
	}()
	return nil
}

func (ts *termSession) clientList() []*termClient {
	out := make([]*termClient, 0, len(ts.clients))
	for c := range ts.clients {
		out = append(out, c)
	}
	return out
}

func (ts *termSession) output(chunk []byte) {
	ts.mu.Lock()
	if chunk = ts.tap(chunk); len(chunk) == 0 {
		ts.mu.Unlock()
		return
	}
	ts.modes.feed(chunk)
	ts.total += int64(len(chunk))
	ts.buf = append(ts.buf, chunk...)
	if len(ts.buf) > 2*termReplay {
		ts.buf = append(make([]byte, 0, 2*termReplay), ts.buf[len(ts.buf)-termReplay:]...)
	}
	clients := ts.clientList()
	ts.mu.Unlock()
	for _, c := range clients {
		c.send(termOut{data: chunk})
	}
}

// attach 把浏览器接到会话上：先把回放放进它的队列，之后的输出跟在后面。会话已经结束时返回 false。
func (ts *termSession) attach(c *termClient) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.done {
		return false
	}
	tail := ts.buf
	if len(tail) > termReplay {
		tail = tail[len(tail)-termReplay:]
	}
	replay := []byte{}
	if ts.total > int64(len(tail)) {
		// 前面的被截掉了：从一个转义序列的开头（没有就从下一行）接着放，并补上现在的模式。
		for i, ch := range tail[:min(len(tail), 8<<10)] {
			if ch == 0x1b || (ch == '\n' && i+1 < len(tail)) {
				if ch == '\n' {
					i++
				}
				tail = tail[i:]
				break
			}
		}
		replay = append(replay, ts.modes.prefix()...)
	}
	replay = append(replay, tail...)
	c.ch <- termOut{data: replay}
	ts.clients[c] = struct{}{}
	ts.detached = time.Time{}
	return true
}

func (ts *termSession) detach(c *termClient) {
	ts.mu.Lock()
	delete(ts.clients, c)
	if len(ts.clients) == 0 {
		ts.detached = time.Now()
	}
	ts.mu.Unlock()
}

func (ts *termSession) resize(rows, cols int) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.setSize(rows, cols)
}

func (ts *termSession) setSize(rows, cols int) {
	if ts.done {
		return
	}
	ts.rows, ts.cols = rows, cols
	_ = ts.sess.WindowChange(rows, cols)
}

// redraw 让全屏程序整屏重画：窗口大小抖一下，它会收到 SIGWINCH。只在备用屏里才做；
// omp 不用备用屏，但也是自己画界面的，一样要。
func (ts *termSession) redraw() {
	ts.mu.Lock()
	rows, cols := ts.rows, max(ts.cols-1, 20)
	alt := ts.modes.alt() || ts.agent
	if alt {
		ts.setSize(rows, cols)
	}
	ts.mu.Unlock()
	if !alt {
		return
	}
	time.Sleep(150 * time.Millisecond)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.rows == rows && ts.cols == cols { // 这期间浏览器没有改过大小
		ts.setSize(rows, cols+1)
	}
}

func (ts *termSession) write(b []byte) error {
	ts.inMu.Lock()
	defer ts.inMu.Unlock()
	_, err := ts.stdin.Write(b)
	return err
}

// termReap 关掉太久没有浏览器连着的会话。
func (s *Server) termReap() {
	for range time.Tick(time.Minute) {
		s.tm.mu.Lock()
		var old, blank []*termSession
		for _, ts := range s.tm.sessions {
			ts.mu.Lock()
			keep := termDetachKeep
			if ts.agent {
				keep = agentDetachKeep
				if ts.batch.Load() {
					keep = batchIdle
				}
			}
			if !ts.detached.IsZero() && !ts.busy.Load() {
				if away := time.Since(ts.detached); away > keep {
					old = append(old, ts)
				} else if ts.agent && away > agentBlankKeep {
					blank = append(blank, ts)
				}
			}
			ts.mu.Unlock()
		}
		s.tm.mu.Unlock()
		for _, ts := range blank {
			if _, saved := s.savedConvo(ts.hostID, s.convoOf(ts)); !saved {
				ts.kill("空对话没人看，已关闭")
			}
		}
		for _, ts := range old {
			ts.kill("太久没人连，已关闭")
		}
	}
}

// termKillHost 结束一台服务器的所有终端。
func (s *Server) termKillHost(id int64, why string) {
	s.tm.mu.Lock()
	var list []*termSession
	for _, ts := range s.tm.sessions {
		if ts.hostID == id {
			list = append(list, ts)
		}
	}
	s.tm.mu.Unlock()
	for _, ts := range list {
		ts.kill(why)
	}
}

// termSessions 列出还活着的终端会话，终端页打开时按它恢复标签。
func (s *Server) termSessions(w http.ResponseWriter, r *http.Request) {
	type item struct {
		ID      string `json:"id"`
		HostID  int64  `json:"host_id"`
		Created int64  `json:"created"`
		Clients int    `json:"clients"`
	}
	out := []item{}
	s.tm.mu.Lock()
	for _, ts := range s.tm.sessions {
		if ts.agent {
			continue
		}
		ts.mu.Lock()
		out = append(out, item{ID: ts.id, HostID: ts.hostID, Created: ts.created.UnixMilli(), Clients: len(ts.clients)})
		ts.mu.Unlock()
	}
	s.tm.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created < out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	writeJSON(w, map[string]any{"sessions": out})
}

// termClose 是关掉标签：结束会话，shell 和里面的前台程序会收到挂断信号。
func (s *Server) termClose(w http.ResponseWriter, r *http.Request) {
	s.tm.mu.Lock()
	ts := s.tm.sessions[r.PathValue("sid")]
	s.tm.mu.Unlock()
	if ts != nil {
		ts.kill("终端已关闭")
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.serveTerm(w, r, id, s.termGet(r.URL.Query().Get("session"), id), s.termNew)
}

// serveTerm 把浏览器的 WebSocket 接到会话 ts 上；ts 是 nil 或者已经结束时用 start 新开一个。
func (s *Server) serveTerm(w http.ResponseWriter, r *http.Request, id int64, ts *termSession, start func(hostID int64, rows, cols int) (*termSession, error)) {
	login, unregister := s.auth.trackSocket(r)
	defer unregister()
	if login.Err() != nil {
		signedOut(w)
		return
	}
	// websocket.Accept 默认只接受和 Host 同源的 Origin，挡住跨站 WebSocket 劫持。
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(1 << 20)
	stop := context.AfterFunc(login, func() { _ = ws.CloseNow() })
	defer stop()
	ctx, cancel := context.WithCancel(login)
	defer cancel()
	var wmu sync.Mutex
	send := func(typ websocket.MessageType, b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, c := context.WithTimeout(ctx, 30*time.Second)
		defer c()
		return ws.Write(wctx, typ, b)
	}
	sendCtl := func(m termMsg) {
		b, _ := json.Marshal(m)
		_ = send(websocket.MessageText, b)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	cols := clampDim(r.URL.Query().Get("cols"), 120, 20, 500)
	rows := clampDim(r.URL.Query().Get("rows"), 32, 5, 300)
	c := &termClient{ch: make(chan termOut, 64), gone: make(chan struct{})}
	resumed := ts != nil && ts.attach(c)
	if !resumed {
		if ts, err = start(id, rows, cols); err != nil {
			var fatal fatalError
			sendCtl(termMsg{Type: "exit", Msg: err.Error(), Fatal: errors.As(err, &fatal)})
			return
		}
		if !ts.attach(c) {
			sendCtl(termMsg{Type: "exit", Msg: "终端刚打开就退出了"})
			return
		}
	}
	defer ts.detach(c)
	if resumed {
		ts.resize(rows, cols)
	}
	ready := termMsg{Type: "ready", Session: ts.id, Resumed: resumed, Dir: ts.dir, Convo: s.convoOf(ts)}
	if ts.conn != nil {
		ready.Via, ready.Region = ts.conn.way.via, ts.conn.way.region
	}
	sendCtl(ready)
	if resumed {
		log.Printf("服务器 %d 接回会话", id)
		go ts.redraw()
	}

	// kshell到服务器的 SSH 往返延迟：用 SSH 保活请求量。
	go func() {
		if ts.conn == nil {
			return
		}
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			rtt, err := ts.conn.ping(sshPingTimeout)
			if err != nil {
				s.drop(ts.conn) // 不用等到下一轮保活才发现断了
				return
			}
			sendCtl(termMsg{Type: "latency", Ms: float64(rtt.Microseconds()) / 1000})
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	// 浏览器 → 服务器
	go func() {
		defer cancel()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil || ctx.Err() != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if ts.write(data) != nil {
					return
				}
				continue
			}
			var m termMsg
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			if m.Type == "resize" && m.Cols > 0 && m.Rows > 0 {
				ts.resize(min(m.Rows, 300), min(m.Cols, 500))
			} else if m.Type == "use" {
				ts.used.Store(time.Now().UnixNano())
			}
		}
	}()
	// 会话 → 浏览器。浏览器断开只是从会话上摘下来，shell 留着。
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.gone:
			return
		case o := <-c.ch:
			if o.ctl != nil {
				sendCtl(*o.ctl)
				return
			}
			if len(o.data) > 0 && send(websocket.MessageBinary, o.data) != nil {
				return
			}
		}
	}
}
