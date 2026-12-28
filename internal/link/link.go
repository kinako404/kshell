// Package link 是 kshell 和客户端（cmd/kshell-client）之间的隧道：一条 WebSocket 里跑 SSH
// 协议，借它的加密、多路复用和流量控制。客户端按令牌里的指纹认面板，面板按令牌认客户端。
// 开哪些端口、连到哪里都由面板说了算，客户端只照做。
package link

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	reqListen   = "listen@kshell"   // 面板 → 客户端：开一个监听
	reqUnlisten = "unlisten@kshell" // 面板 → 客户端：关掉它
	reqBye      = "bye@kshell"      // 面板 → 客户端：为什么要断开
	reqPing     = "ping@kshell"
	chanAccept  = "accept@kshell" // 客户端 → 面板：监听的端口上来了一条连接
	chanDial    = "dial@kshell"   // 面板 → 客户端：从客户端那边连一个地址

	handshakeTimeout = 20 * time.Second
	dialTimeout      = 15 * time.Second
	// Cloudflare 100 秒没有数据就断，要比它勤
	pingEvery   = 25 * time.Second
	pingTimeout = 15 * time.Second
)

// Info 是客户端连上时报的自己的情况。
type Info struct {
	Host    string `json:"host"`
	OS      string `json:"os"`
	Version string `json:"version"`
	LAN     bool   `json:"lan"` // 允许面板从它那边往外连
}

// Token 是客户端的令牌：Secret 证明自己，Key 是面板密钥的指纹。
type Token struct{ Secret, Key string }

var tokenRe = regexp.MustCompile(`^KSlink-([a-z2-7]{32})-([0-9a-f]{32})$`)

func NewToken(key ssh.PublicKey) (Token, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return Token{}, err
	}
	return Token{strings.ToLower(base32.StdEncoding.EncodeToString(raw)), keyID(key)}, nil
}

func ParseToken(s string) (Token, error) {
	m := tokenRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Token{}, errors.New("令牌不完整，要从 KSlink- 开始整串复制")
	}
	return Token{m[1], m[2]}, nil
}

func (t Token) String() string { return "KSlink-" + t.Secret + "-" + t.Key }

func keyID(key ssh.PublicKey) string {
	sum := sha256.Sum256(key.Marshal())
	return hex.EncodeToString(sum[:16])
}

type listenMsg struct {
	ID   int64  `json:"id"`
	Addr string `json:"addr"`
	To   string `json:"to,omitempty"` // 通到哪里，给人看的
}

// Peer 是面板这头的一个在线客户端。
type Peer struct {
	conn ssh.Conn
	kill func() error
	done chan struct{}

	mu        sync.Mutex
	listeners map[int64]*listener
}

// Accept 在 nc 上和客户端握手；check 认令牌，返回客户端编号。kill 立刻断开底下的连接。
func Accept(nc net.Conn, kill func() error, key ssh.Signer, check func(secret string) (int64, error)) (*Peer, int64, Info, error) {
	var id int64
	cfg := &ssh.ServerConfig{MaxAuthTries: 2, ServerVersion: "SSH-2.0-kshell",
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (_ *ssh.Permissions, err error) {
			id, err = check(string(pw))
			return nil, err
		}}
	cfg.AddHostKey(key)
	_ = nc.SetDeadline(time.Now().Add(handshakeTimeout))
	conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		_ = kill()
		return nil, 0, Info{}, err
	}
	_ = nc.SetDeadline(time.Time{})
	var info Info
	_ = json.Unmarshal([]byte(conn.User()), &info)
	p := &Peer{conn: conn, kill: kill, done: make(chan struct{}), listeners: map[int64]*listener{}}
	go func() {
		_ = conn.Wait()
		close(p.done)
	}()
	go keepalive(conn, kill, p.done)
	go func() {
		for r := range reqs {
			reply(r, r.Type == reqPing, "")
		}
	}()
	go func() {
		for nc := range chans {
			go p.incoming(nc)
		}
	}()
	return p, id, info, nil
}

func (p *Peer) Done() <-chan struct{} { return p.done }

// Close 断开客户端，why 会显示在它那边；不写 why 的话它会马上重连。
func (p *Peer) Close(why string) {
	t := time.AfterFunc(2*time.Second, func() { _ = p.kill() })
	defer t.Stop()
	_, _, _ = p.conn.SendRequest(reqBye, true, []byte(why))
	_ = p.kill()
}

func (p *Peer) incoming(nc ssh.NewChannel) {
	if nc.ChannelType() != chanAccept || len(nc.ExtraData()) != 8 {
		_ = nc.Reject(ssh.UnknownChannelType, "")
		return
	}
	p.mu.Lock()
	l := p.listeners[int64(binary.BigEndian.Uint64(nc.ExtraData()))]
	p.mu.Unlock()
	if l == nil {
		_ = nc.Reject(ssh.Prohibited, "这个端口已经关了")
		return
	}
	c, err := open(nc.Accept())
	if err != nil {
		return
	}
	select {
	case l.ch <- c:
	case <-l.done:
		c.Close()
	case <-p.done:
	}
}

// Listen 让客户端监听 addr；id 由调用方定，同一个客户端上不能重复。to 说明通到哪里，显示在客户端上。
func (p *Peer) Listen(id int64, addr, to string) (net.Listener, error) {
	l := &listener{p: p, id: id, addr: addr, ch: make(chan net.Conn), done: make(chan struct{})}
	p.mu.Lock()
	if p.listeners[id] != nil {
		p.mu.Unlock()
		return nil, errors.New("这个端口还没关完")
	}
	p.listeners[id] = l
	p.mu.Unlock()
	msg, _ := json.Marshal(listenMsg{id, addr, to})
	ok, why, err := p.conn.SendRequest(reqListen, true, msg)
	if err == nil && !ok {
		err = errors.New(string(why))
	}
	if err != nil {
		p.forget(id)
		return nil, err
	}
	return l, nil
}

func (p *Peer) forget(id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.listeners, id)
}

// Dial 从客户端那边连 target。
func (p *Peer) Dial(ctx context.Context, target string) (net.Conn, error) {
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := open(p.conn.OpenChannel(chanDial, []byte(target)))
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		var refused *ssh.OpenChannelError
		if errors.As(r.err, &refused) {
			return nil, errors.New(refused.Message)
		}
		return r.c, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.err == nil {
				r.c.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

type listener struct {
	p    *Peer
	id   int64
	addr string
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	case <-l.p.done:
		return nil, ErrOffline
	}
}

func (l *listener) Close() error {
	l.once.Do(func() {
		close(l.done)
		msg, _ := json.Marshal(listenMsg{ID: l.id})
		_, _, _ = l.p.conn.SendRequest(reqUnlisten, true, msg)
		l.p.forget(l.id)
	})
	return nil
}

func (l *listener) Addr() net.Addr { return addr(l.addr) }

// ErrOffline 表示客户端没连着。
var ErrOffline = errors.New("客户端不在线")

type addr string

func (addr) Network() string  { return "kshell" }
func (a addr) String() string { return string(a) }

// conn 把 SSH 通道当 net.Conn 用；不支持超时。
type conn struct{ ssh.Channel }

func open(ch ssh.Channel, reqs <-chan *ssh.Request, err error) (net.Conn, error) {
	if err != nil {
		return nil, err
	}
	go ssh.DiscardRequests(reqs)
	return conn{ch}, nil
}

func (conn) LocalAddr() net.Addr              { return addr("tunnel") }
func (conn) RemoteAddr() net.Addr             { return addr("tunnel") }
func (conn) SetDeadline(time.Time) error      { return errors.ErrUnsupported }
func (conn) SetReadDeadline(time.Time) error  { return errors.ErrUnsupported }
func (conn) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }

func reply(r *ssh.Request, ok bool, msg string) {
	if r.WantReply {
		_ = r.Reply(ok, []byte(msg))
	}
}

// keepalive 定时问一下对面，不答就断开。
func keepalive(c ssh.Conn, kill func() error, done <-chan struct{}) {
	tick := time.NewTicker(pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		t := time.AfterFunc(pingTimeout, func() { _ = kill() })
		_, _, err := c.SendRequest(reqPing, true, nil)
		t.Stop()
		if err != nil {
			return
		}
	}
}

// Pipe 双向转发；一边发完了只关对面的写方向，另一个方向继续收。
func Pipe(a, b net.Conn) {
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
