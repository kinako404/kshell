package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 端口转发。“本机”指运行 kshell 的这台机器：
//   - local：本机监听 listen，经服务器连到 target（ssh -L）
//   - remote：服务器上监听 listen，连到本机能访问的 target（ssh -R）
//   - dynamic：本机监听 listen，当 SOCKS5 代理用，从服务器出去（ssh -D）
//
// 开着的转发会记住，kshell 重启后自动恢复；SSH 断了会自动重连。

const (
	fwLocal   = "local"
	fwRemote  = "remote"
	fwDynamic = "dynamic"
)

type Forward struct {
	ID      int64  `json:"id"`
	HostID  int64  `json:"host_id"`
	Kind    string `json:"kind"`
	Listen  string `json:"listen"`
	Target  string `json:"target"`
	Note    string `json:"note"`
	Enabled bool   `json:"enabled"`

	Status string `json:"status"` // off / starting / on / error
	Err    string `json:"err"`
	Conns  int    `json:"conns"`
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
	rs, err := s.db.Query(`SELECT id, host_id, kind, listen, target, note, enabled FROM forwards ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Forward{}
	for rs.Next() {
		var f Forward
		if err := rs.Scan(&f.ID, &f.HostID, &f.Kind, &f.Listen, &f.Target, &f.Note, &f.Enabled); err != nil {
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

// runForward 一直跑到被停掉；监听失败、SSH 断开时隔一会儿重试。
func (s *Server) runForward(ctx context.Context, f Forward, run *forwardRun) {
	wait := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		var err error
		if f.Kind == fwRemote {
			err = s.serveRemote(ctx, f, run)
		} else {
			err = s.serveLocal(ctx, f, run)
		}
		if ctx.Err() != nil {
			return
		}
		run.set("error", err)
		log.Printf("转发 %d 出错: %v", f.ID, err)
		if time.Since(start) > time.Minute {
			wait = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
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

func (s *Server) serveLocal(ctx context.Context, f Forward, run *forwardRun) error {
	ln, err := net.Listen("tcp", f.Listen)
	if err != nil {
		return fmt.Errorf("监听不了 %s：%v", f.Listen, err)
	}
	return acceptLoop(ctx, ln, run, func(c net.Conn) {
		target := f.Target
		if f.Kind == fwDynamic {
			_ = c.SetDeadline(time.Now().Add(20 * time.Second))
			var err error
			if target, err = socksRequest(c); err != nil {
				return
			}
		}
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		sc, release, err := s.acquire(dctx, f.HostID, nil)
		if err != nil {
			run.set("error", err)
			if f.Kind == fwDynamic {
				socksReply(c, 1)
			}
			return
		}
		defer release()
		up, err := sc.client.DialContext(dctx, "tcp", target)
		if f.Kind == fwDynamic {
			code := byte(0)
			if err != nil {
				code = 5
			}
			socksReply(c, code)
			_ = c.SetDeadline(time.Time{})
		}
		if err != nil {
			if f.Kind == fwLocal {
				run.set("on", fmt.Errorf("服务器连不到 %s：%v", target, err))
			}
			return
		}
		run.set("on", nil)
		pipe(c, up)
	})
}

func (s *Server) serveRemote(ctx context.Context, f Forward, run *forwardRun) error {
	sc, release, err := s.acquire(ctx, f.HostID, nil)
	if err != nil {
		return err
	}
	defer release()
	ln, err := sc.client.Listen("tcp", f.Listen)
	if err != nil {
		return fmt.Errorf("服务器上监听不了 %s：%v", f.Listen, err)
	}
	return acceptLoop(ctx, ln, run, func(c net.Conn) {
		up, err := net.DialTimeout("tcp", f.Target, 15*time.Second)
		if err != nil {
			run.set("on", fmt.Errorf("本机连不到 %s：%v", f.Target, err))
			return
		}
		run.set("on", nil)
		pipe(c, up)
	})
}

// pipe 双向转发；一边发完了只关对面的写方向，另一个方向继续收。
func pipe(a, b net.Conn) {
	defer b.Close()
	copyHalf := func(dst, src net.Conn, done chan<- struct{}) {
		_, err := io.Copy(dst, src)
		cw, ok := dst.(interface{ CloseWrite() error })
		if err != nil || !ok || cw.CloseWrite() != nil {
			dst.Close()
		}
		done <- struct{}{}
	}
	done := make(chan struct{}, 2)
	go copyHalf(a, b, done)
	go copyHalf(b, a, done)
	<-done
	<-done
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
	writeJSON(w, map[string]any{"forwards": list})
}

func (s *Server) addForward(w http.ResponseWriter, r *http.Request) {
	var f Forward
	if !decodeBody(w, r, &f) {
		return
	}
	bad := func(err error) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error()) }
	if _, err := s.st.Host(f.HostID); err != nil {
		bad(err)
		return
	}
	var err error
	if f.Listen, err = normAddr(f.Listen, "监听地址"); err != nil {
		bad(err)
		return
	}
	switch f.Kind {
	case fwLocal, fwRemote:
		if f.Target, err = normAddr(f.Target, "目标地址"); err != nil {
			bad(err)
			return
		}
	case fwDynamic:
		f.Target = ""
		host, _, _ := net.SplitHostPort(f.Listen)
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			bad(errors.New("SOCKS5 代理没有密码，只能监听 127.0.0.1"))
			return
		}
	default:
		bad(errors.New("转发类型不对"))
		return
	}
	f.Note, f.Enabled = truncRunes(strings.TrimSpace(f.Note), 200), true
	res, err := s.st.db.Exec(`INSERT INTO forwards (host_id, kind, listen, target, note, enabled) VALUES (?,?,?,?,?,1)`,
		f.HostID, f.Kind, f.Listen, f.Target, f.Note)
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

func (s *Server) removeForwardsOf(hostID int64) error {
	list, err := s.st.Forwards()
	if err != nil {
		return err
	}
	for _, f := range list {
		if f.HostID == hostID {
			s.stopForward(f.ID)
		}
	}
	_, err = s.st.db.Exec(`DELETE FROM forwards WHERE host_id = ?`, hostID)
	return err
}
