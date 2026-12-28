package link

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

type Client struct {
	URL   *url.URL // 面板地址
	Token Token
	Info  Info
	Logf  func(format string, args ...any)
}

// ParseURL 整理用户给的面板地址，没写协议的当 https。
func ParseURL(s string) (*url.URL, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("面板地址不对，要像 https://shell.example.com 这样")
	}
	u.RawQuery, u.Fragment = "", ""
	return u, nil
}

// Run 一直连着面板，断了自动重连，直到 ctx 结束。
func (c *Client) Run(ctx context.Context) {
	wait := time.Second
	for {
		start := time.Now()
		bye, err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > 10*time.Second {
			wait = time.Second
		}
		if bye != "" { // 面板主动断的，急着重连也没用
			err, wait = errors.New(bye), 30*time.Second
		}
		c.Logf("%v，%v 后重连", err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
}

func (c *Client) session(ctx context.Context) (bye string, err error) {
	dctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	ws, resp, err := websocket.Dial(dctx, c.URL.JoinPath("tunnel").String(), nil)
	cancel()
	if err != nil {
		if resp != nil {
			return "", httpError(resp.StatusCode)
		}
		return "", fmt.Errorf("连不上面板：%w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	user, _ := json.Marshal(c.Info)
	wrongKey := false
	_ = nc.SetDeadline(time.Now().Add(handshakeTimeout))
	conn, chans, reqs, err := ssh.NewClientConn(nc, c.URL.Host, &ssh.ClientConfig{
		User: string(user), Auth: []ssh.AuthMethod{ssh.Password(c.Token.Secret)}, ClientVersion: "SSH-2.0-kshell-client",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if keyID(key) != c.Token.Key {
				wrongKey = true
				return errors.New("指纹不对")
			}
			return nil
		},
	})
	switch {
	case wrongKey:
		return "这个地址不是生成令牌的那个面板", nil
	case err != nil && strings.Contains(err.Error(), "unable to authenticate"):
		return "令牌不对，或者这个客户端已经在面板里删除", nil
	case err != nil:
		return "", fmt.Errorf("和面板握手失败：%w", err)
	}
	_ = nc.SetDeadline(time.Time{})
	c.Logf("已连上 %s", c.URL.Host)

	s := &session{c: c, conn: conn, ls: map[int64]net.Listener{}}
	done := make(chan struct{})
	go keepalive(conn, ws.CloseNow, done)
	go func() {
		for nc := range chans {
			go s.dial(ctx, nc)
		}
	}()
	for r := range reqs {
		s.request(r)
	}
	err = conn.Wait()
	close(done)
	s.closeAll()
	return s.bye, fmt.Errorf("和面板的连接断了：%w", err)
}

func httpError(code int) error {
	switch code {
	case http.StatusForbidden:
		return errors.New("面板拒绝连接：它被紧急锁定了，或者只允许 https")
	case http.StatusNotFound, http.StatusOK:
		return errors.New("这个地址上没有组网接口：检查地址，或者面板版本太旧")
	}
	return fmt.Errorf("面板返回 HTTP %d，检查反向代理有没有放行 WebSocket", code)
}

type session struct {
	c    *Client
	conn ssh.Conn
	bye  string // 只在处理请求的那个 goroutine 里用

	mu sync.Mutex
	ls map[int64]net.Listener
}

func (s *session) request(r *ssh.Request) {
	switch r.Type {
	case reqPing:
		reply(r, true, "")
	case reqBye:
		s.bye = string(r.Payload)
		reply(r, true, "")
	case reqListen, reqUnlisten:
		var m listenMsg
		if err := json.Unmarshal(r.Payload, &m); err != nil {
			reply(r, false, "请求格式不对")
			return
		}
		s.unlisten(m.ID)
		if r.Type == reqListen {
			if err := s.listen(m); err != nil {
				s.c.Logf("监听不了 %s：%v", m.Addr, err)
				reply(r, false, err.Error())
				return
			}
			s.c.Logf("打开 %s", m.Addr)
		}
		reply(r, true, "")
	default:
		reply(r, false, "")
	}
}

func (s *session) listen(m listenMsg) error {
	ln, err := net.Listen("tcp", m.Addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ls[m.ID] = ln
	s.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			go func() {
				defer c.Close()
				up, err := open(s.conn.OpenChannel(chanAccept, binary.BigEndian.AppendUint64(nil, uint64(m.ID))))
				if err == nil {
					Pipe(c, up)
				}
			}()
		}
	}()
	return nil
}

func (s *session) unlisten(id int64) {
	s.mu.Lock()
	ln := s.ls[id]
	delete(s.ls, id)
	s.mu.Unlock()
	if ln != nil {
		s.c.Logf("关闭 %s", ln.Addr())
		ln.Close()
	}
}

func (s *session) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ln := range s.ls {
		ln.Close()
	}
}

func (s *session) dial(ctx context.Context, nc ssh.NewChannel) {
	if nc.ChannelType() != chanDial {
		_ = nc.Reject(ssh.UnknownChannelType, "")
		return
	}
	target := string(nc.ExtraData())
	if !s.c.Info.LAN {
		_ = nc.Reject(ssh.Prohibited, "客户端没有允许访问它的内网，启动时要加 -lan")
		return
	}
	d := net.Dialer{Timeout: dialTimeout}
	up, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	c, err := open(nc.Accept())
	if err != nil {
		up.Close()
		return
	}
	defer c.Close()
	Pipe(c, up)
}
