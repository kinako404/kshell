package app

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"kshell/internal/link"
)

// 端口转发：在 src 上监听 listen，从 dst 连到 target；socks 的由代理请求决定连哪里。
// src、dst 是节点：kshell（运行 kshell 的这台机器）、h<编号>（服务器，走 SSH）、
// c<编号>（组网客户端，见 tunnel.go）。
//
// 开着的转发会记住，kshell 重启后自动恢复；SSH 或客户端断了会自动重连。

const nodeSelf = "kshell"

var nodeRe = regexp.MustCompile(`^(?:kshell|[hc][1-9]\d{0,17})$`)

func hostNode(id int64) string   { return "h" + strconv.FormatInt(id, 10) }
func clientNode(id int64) string { return "c" + strconv.FormatInt(id, 10) }

func nodeID(node string) int64 {
	id, _ := strconv.ParseInt(node[1:], 10, 64)
	return id
}

type Forward struct {
	ID      int64  `json:"id"`
	Src     string `json:"src"`
	Dst     string `json:"dst"`
	Socks   bool   `json:"socks"`
	Listen  string `json:"listen"`
	Target  string `json:"target"`
	Note    string `json:"note"`
	Enabled bool   `json:"enabled"`

	Status string `json:"status"` // off / starting / waiting（等客户端上线）/ on / error
	Err    string `json:"err"`
	Conns  int    `json:"conns"`
}

// migrateForwards：以前只有 kind（local / remote / dynamic）加服务器编号。
func migrateForwards(db *sql.DB) error {
	var done bool
	if err := db.QueryRow(`SELECT count(*) > 0 FROM pragma_table_info('forwards') WHERE name = 'src'`).Scan(&done); err != nil || done {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE forwards ADD COLUMN src TEXT NOT NULL DEFAULT 'kshell'`,
		`ALTER TABLE forwards ADD COLUMN dst TEXT NOT NULL DEFAULT 'kshell'`,
		`UPDATE forwards SET src = 'h' || host_id WHERE kind = 'remote'`,
		`UPDATE forwards SET dst = 'h' || host_id WHERE kind <> 'remote'`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type forwardRun struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	status string
	err    string
	conns  int
}

func (f *forwardRun) set(status string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.err = status, errString(err)
}

func (f *forwardRun) count(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conns += n
}

type forwardManager struct {
	mu   sync.Mutex
	runs map[int64]*forwardRun
}

func (s *Store) Forwards() ([]Forward, error) {
	rs, err := s.db.Query(`SELECT id, src, dst, kind = 'dynamic', listen, target, note, enabled FROM forwards ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Forward{}
	for rs.Next() {
		var f Forward
		if err := rs.Scan(&f.ID, &f.Src, &f.Dst, &f.Socks, &f.Listen, &f.Target, &f.Note, &f.Enabled); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rs.Err()
}

func (s *Server) startForwards() error {
	list, err := s.st.Forwards()
	if err != nil {
		return err
	}
	for _, f := range list {
		if f.Enabled {
			s.startForward(f)
		}
	}
	return nil
}

func (s *Server) startForward(f Forward) {
	s.fw.mu.Lock()
	defer s.fw.mu.Unlock()
	if s.fw.runs[f.ID] != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	run := &forwardRun{cancel: cancel, done: make(chan struct{}), status: "starting"}
	s.fw.runs[f.ID] = run
	go func() {
		defer close(run.done)
		s.runForward(ctx, f, run)
	}()
}

// stopForward 停掉转发并等监听端口放开。
func (s *Server) stopForward(id int64) {
	s.fw.mu.Lock()
	run := s.fw.runs[id]
	delete(s.fw.runs, id)
	s.fw.mu.Unlock()
	if run == nil {
		return
	}
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(5 * time.Second):
	}
}

// runForward 一直跑到被停掉；监听失败、断线时隔一会儿重试，有客户端上线就马上试。
func (s *Server) runForward(ctx context.Context, f Forward, run *forwardRun) {
	wait := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		changed := s.tun.changed()
		err := s.serveForward(ctx, f, run)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, link.ErrOffline) {
			run.set("waiting", nil)
		} else {
			run.set("error", err)
			log.Printf("转发 %d 出错: %v", f.ID, err)
		}
		if time.Since(start) > time.Minute {
			wait = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
}

func acceptLoop(ctx context.Context, ln net.Listener, run *forwardRun, handle func(net.Conn)) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	defer ln.Close()
	run.set("on", nil)
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			run.count(1)
			defer run.count(-1)
			defer c.Close()
			stop := context.AfterFunc(ctx, func() { c.Close() })
			defer stop()
			handle(c)
		}()
	}
}

func (s *Server) serveForward(ctx context.Context, f Forward, run *forwardRun) error {
	ln, release, err := s.listenOn(ctx, f)
	if err != nil {
		return err
	}
	defer release()
	return acceptLoop(ctx, ln, run, func(c net.Conn) {
		target := f.Target
		if f.Socks {
			t := time.AfterFunc(20*time.Second, func() { c.Close() })
			var err error
			target, err = socksRequest(c)
			if !t.Stop() || err != nil {
				return
			}
		}
		up, release, err := s.dialFrom(ctx, f.Dst, target)
		if f.Socks {
			code := byte(0)
			if err != nil {
				code = 5
			}
			socksReply(c, code)
		}
		if err != nil {
			if !f.Socks || errors.Is(err, errNoRoute) {
				run.set("on", fmt.Errorf("连不到 %s：%w", target, err))
			}
			return
		}
		defer release()
		run.set("on", nil)
		link.Pipe(c, up)
	})
}

func (s *Server) nodeName(node string) string {
	table := map[byte]string{'h': "hosts", 'c': "clients"}[node[0]]
	if table == "" {
		return "kshell 本机"
	}
	var name string
	_ = s.st.db.QueryRow(`SELECT name FROM `+table+` WHERE id = ?`, nodeID(node)).Scan(&name)
	return name
}

// listenOn 在 f.Src 上监听；监听关掉之后调用 release。
func (s *Server) listenOn(ctx context.Context, f Forward) (ln net.Listener, release func(), err error) {
	release = func() {}
	switch f.Src[0] {
	case 'h':
		var sc *sshConn
		if sc, release, err = s.acquire(ctx, nodeID(f.Src), nil); err != nil {
			return nil, nil, err
		}
		if ln, err = sc.client.Listen("tcp", f.Listen); err != nil {
			release()
		}
	case 'c':
		var p *link.Peer
		if p, err = s.tun.peer(nodeID(f.Src)); err == nil {
			to := f.Target
			if f.Socks {
				to = "SOCKS5 代理"
			}
			ln, err = p.Listen(f.ID, f.Listen, s.nodeName(f.Dst)+" "+to)
		}
	default:
		ln, err = net.Listen("tcp", f.Listen)
	}
	if errors.Is(err, link.ErrOffline) {
		return nil, nil, err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("监听不了 %s：%w", f.Listen, err)
	}
	return ln, release, nil
}

// errNoRoute 表示出口本身连不上，和目标地址无关。
var errNoRoute = errors.New("出口连不上")

// dialFrom 从 node 那边连 target；用完调用 release。
func (s *Server) dialFrom(ctx context.Context, node, target string) (c net.Conn, release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	release = func() {}
	switch node[0] {
	case 'h':
		sc, done, err := s.acquire(ctx, nodeID(node), nil)
		if err != nil {
			return nil, nil, fmt.Errorf("%w：%w", errNoRoute, err)
		}
		if c, err = sc.client.DialContext(ctx, "tcp", target); err != nil {
			done()
			return nil, nil, err
		}
		return c, done, nil
	case 'c':
		p, err := s.tun.peer(nodeID(node))
		if err != nil {
			return nil, nil, fmt.Errorf("%w：%w", errNoRoute, err)
		}
		c, err = p.Dial(ctx, target)
		return c, release, err
	}
	var d net.Dialer
	c, err = d.DialContext(ctx, "tcp", target)
	return c, release, err
}

// socksRequest 做完 SOCKS5 的握手（无认证、只支持 CONNECT），返回要连的地址。
func socksRequest(c net.Conn) (string, error) {
	buf := make([]byte, 256)
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		return "", err
	}
	if buf[0] != 5 {
		return "", errors.New("不是 SOCKS5")
	}
	if _, err := io.ReadFull(c, buf[:buf[1]]); err != nil {
		return "", err
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return "", err
	}
	if _, err := io.ReadFull(c, buf[:4]); err != nil {
		return "", err
	}
	if buf[1] != 1 {
		socksReply(c, 7)
		return "", errors.New("只支持 CONNECT")
	}
	var host string
	switch buf[3] {
	case 1, 4:
		n := net.IPv4len
		if buf[3] == 4 {
			n = net.IPv6len
		}
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			return "", err
		}
		host = net.IP(buf[:n]).String()
	case 3:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return "", err
		}
		n := int(buf[0])
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			return "", err
		}
		host = string(buf[:n])
	default:
		socksReply(c, 8)
		return "", errors.New("地址类型不支持")
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(buf[:2])))), nil
}

func socksReply(c net.Conn, code byte) {
	_, _ = c.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0})
}

// normAddr 把“端口”或“地址:端口”整理成地址:端口，没写地址用 127.0.0.1。
func normAddr(v, what string) (string, error) {
	v = strings.TrimSpace(v)
	if !strings.Contains(v, ":") {
		v = "127.0.0.1:" + v
	}
	host, port, err := net.SplitHostPort(v)
	if err != nil {
		return "", fmt.Errorf("%s要写成 地址:端口", what)
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("%s的端口要在 1 到 65535 之间", what)
	}
	return net.JoinHostPort(host, port), nil
}

func (s *Server) listForwards(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.Forwards()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.fw.mu.Lock()
	for i := range list {
		list[i].Status = "off"
		if run := s.fw.runs[list[i].ID]; run != nil {
			run.mu.Lock()
			list[i].Status, list[i].Err, list[i].Conns = run.status, run.err, run.conns
			run.mu.Unlock()
		}
	}
	s.fw.mu.Unlock()
	clients, err := s.clients()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"forwards": list, "clients": clients})
}

func (s *Server) addForward(w http.ResponseWriter, r *http.Request) {
	var f Forward
	if !decodeBody(w, r, &f) {
		return
	}
	bad := func(err error) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error()) }
	for _, node := range []string{f.Src, f.Dst} {
		var err error
		switch {
		case !nodeRe.MatchString(node):
			err = errors.New("入口或出口不对")
		case node[0] == 'h':
			_, err = s.st.Host(nodeID(node))
		case node[0] == 'c':
			err = s.st.clientExists(nodeID(node))
		}
		if err != nil {
			bad(err)
			return
		}
	}
	if f.Src == f.Dst {
		bad(errors.New("入口和出口不能是同一台机器"))
		return
	}
	var err error
	if f.Listen, err = normAddr(f.Listen, "监听地址"); err != nil {
		bad(err)
		return
	}
	kind := "tcp"
	if f.Socks {
		kind, f.Target = "dynamic", ""
		host, _, _ := net.SplitHostPort(f.Listen)
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			bad(errors.New("SOCKS5 代理没有密码，只能监听 127.0.0.1"))
			return
		}
	} else if f.Target, err = normAddr(f.Target, "目标地址"); err != nil {
		bad(err)
		return
	}
	f.Note, f.Enabled = truncRunes(strings.TrimSpace(f.Note), 200), true
	res, err := s.st.db.Exec(`INSERT INTO forwards (host_id, src, dst, kind, listen, target, note, enabled) VALUES (0,?,?,?,?,?,?,1)`,
		f.Src, f.Dst, kind, f.Listen, f.Target, f.Note)
	if err != nil {
		s.fail(w, err)
		return
	}
	if f.ID, err = res.LastInsertId(); err != nil {
		s.fail(w, err)
		return
	}
	s.startForward(f)
	writeJSON(w, map[string]any{"forward": f})
}

func (s *Server) switchForward(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	list, err := s.st.Forwards()
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, f := range list {
		if f.ID != id {
			continue
		}
		if _, err := s.st.db.Exec(`UPDATE forwards SET enabled = ? WHERE id = ?`, body.Enabled, id); err != nil {
			s.fail(w, err)
			return
		}
		if body.Enabled {
			s.startForward(f)
		} else {
			s.stopForward(id)
		}
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	writeError(w, http.StatusNotFound, "NOT_FOUND", "没有这条转发")
}

func (s *Server) deleteForward(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.stopForward(id)
	if _, err := s.st.db.Exec(`DELETE FROM forwards WHERE id = ?`, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// removeForwardsOf 删掉以 node 为入口或出口的转发。
func (s *Server) removeForwardsOf(node string) error {
	list, err := s.st.Forwards()
	if err != nil {
		return err
	}
	for _, f := range list {
		if f.Src == node || f.Dst == node {
			s.stopForward(f.ID)
		}
	}
	_, err = s.st.db.Exec(`DELETE FROM forwards WHERE src = ? OR dst = ?`, node, node)
	return err
}
