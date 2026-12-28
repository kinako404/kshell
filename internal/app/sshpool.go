package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// SSH 连接池。终端、文件、监控、转发共用一台服务器的连接，规则是：
//   - 用连接的人都拿租约（acquire 返回的 release），有租约的连接不会因为空闲被关掉；
//   - 服务器拒绝再开会话（sshd 的 MaxSessions，默认 10）时另拨一条连接，原来那条不动；
//   - 开会话、保活都有时限，对方没响应时不会一直卡住。

const (
	sshIdle        = 15 * time.Minute
	sshKeepalive   = 30 * time.Second
	sshPingTimeout = 45 * time.Second
	sshOpenTimeout = 20 * time.Second
	sshDialTimeout = 25 * time.Second
)

type sshConn struct {
	hostID int64
	client *ssh.Client
	way    sshRoute
	// releaseJump 还掉跳板机那条连接的租约。
	releaseJump func()
	worked      atomic.Bool // 开成功过会话
	once        sync.Once
	dead        chan struct{}

	// 以下由 sshPool.mu 保护。
	users   int
	last    time.Time
	retired bool // 设置改过，不再给新的人用
}

// fatalError 是重试也没用的连接错误（密码不对、指纹变了、服务器已删除），自动重连遇到它就停。
type fatalError struct{ error }

func (e fatalError) Unwrap() error { return e.error }

type sshPool struct {
	mu    sync.Mutex
	conns map[int64][]*sshConn
	gates sync.Map // host id -> chan struct{}，同一台不并发拨号
}

func (p *sshPool) gate(id int64) chan struct{} {
	g, _ := p.gates.LoadOrStore(id, make(chan struct{}, 1))
	return g.(chan struct{})
}

// pick 找一条能用的连接并加上租约；skip 里的是已经开满会话的。
func (p *sshPool) pick(id int64, skip map[*sshConn]bool) *sshConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns[id] {
		if !c.retired && !skip[c] {
			c.users++
			return c
		}
	}
	return nil
}

func (p *sshPool) remove(c *sshConn) {
	list := p.conns[c.hostID]
	for i, x := range list {
		if x == c {
			p.conns[c.hostID] = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(p.conns[c.hostID]) == 0 {
		delete(p.conns, c.hostID)
	}
}

func (s *Server) releaser(c *sshConn) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.pool.mu.Lock()
			c.users--
			c.last = time.Now()
			s.pool.mu.Unlock()
		})
	}
}

// acquire 返回服务器的一条连接，没有就拨；用完调用 release。
func (s *Server) acquire(ctx context.Context, id int64, skip map[*sshConn]bool) (*sshConn, func(), error) {
	gate := s.pool.gate(id)
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, errors.New("等待 SSH 连接超时")
	}
	defer func() { <-gate }()
	if c := s.pool.pick(id, skip); c != nil {
		return c, s.releaser(c), nil
	}
	h, err := s.st.Host(id)
	if err != nil {
		return nil, nil, fatalError{err}
	}
	want, err := s.st.hostKey(id)
	if err != nil {
		return nil, nil, err
	}
	client, releaseJump, way, err := s.connect(ctx, h, want, func(k ssh.PublicKey) error {
		_, err := s.st.db.Exec(`INSERT OR REPLACE INTO host_keys (host_id, key, first_seen) VALUES (?, ?, ?)`, id, k.Marshal(), time.Now().Unix())
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	c := &sshConn{hostID: id, client: client, way: way, releaseJump: releaseJump, dead: make(chan struct{}), users: 1, last: time.Now()}
	s.pool.mu.Lock()
	s.pool.conns[id] = append(s.pool.conns[id], c)
	s.pool.mu.Unlock()
	if _, err := s.st.db.Exec(`UPDATE hosts SET last_used = ? WHERE id = ?`, time.Now().Unix(), id); err != nil {
		log.Printf("记录使用时间失败: %v", err)
	}
	go func() {
		_ = client.Wait()
		s.drop(c)
	}()
	go s.keepalive(c)
	return c, s.releaser(c), nil
}

// sshRoute 说明一条连接是怎么走的：经过谁（空 = 直连），以及傻瓜跳板查到的国家。
type sshRoute struct{ via, region string }

// connect 拨号并登录（有跳板机或代理就经过它）。want 是记住的主机指纹，nil 表示第一次连，
// 这时交给 first 处理。
func (s *Server) connect(ctx context.Context, h Host, want []byte, first func(ssh.PublicKey) error) (*ssh.Client, func(), sshRoute, error) {
	ctx, cancel := context.WithTimeout(ctx, sshDialTimeout)
	defer cancel()
	cfg := &ssh.ClientConfig{User: h.User}
	switch h.Auth {
	case authPassword:
		cfg.Auth = []ssh.AuthMethod{ssh.Password(h.password), ssh.KeyboardInteractive(func(_, _ string, qs []string, echo []bool) ([]string, error) {
			out := make([]string, len(qs))
			for i := range qs {
				if !echo[i] {
					out[i] = h.password
				}
			}
			return out, nil
		})}
	case authKey:
		k, err := s.st.Key(h.KeyID)
		if err != nil {
			return nil, nil, sshRoute{}, fatalError{err}
		}
		sg, err := k.signer()
		if err != nil {
			return nil, nil, sshRoute{}, fatalError{err}
		}
		cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(sg)}
	}
	changed := false
	cfg.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if want == nil {
			return first(key)
		}
		if !bytes.Equal(want, key.Marshal()) {
			changed = true
			return fmt.Errorf("主机指纹和第一次连接时不一样（现在是 %s），可能是重装过系统，也可能被人劫持。确认没问题后，在服务器列表里“忘记指纹”再连", ssh.FingerprintSHA256(key))
		}
		return nil
	}
	if k, err := ssh.ParsePublicKey(want); err == nil {
		// 服务器有好几种主机密钥时，指定要记住的那一种来比对。
		cfg.HostKeyAlgorithms = []string{k.Type()}
		if k.Type() == ssh.KeyAlgoRSA {
			cfg.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
		}
	}

	addr := net.JoinHostPort(h.Host, strconv.Itoa(h.Port))
	release := func() {}
	var conn net.Conn
	var way sshRoute
	var via *Proxy
	if h.JumpID != 0 {
		j, rel, err := s.acquire(ctx, h.JumpID, nil)
		if err != nil {
			return nil, nil, sshRoute{}, fmt.Errorf("跳板机连不上：%w", err)
		}
		if conn, err = j.client.DialContext(ctx, "tcp", addr); err != nil {
			rel()
			return nil, nil, sshRoute{}, fmt.Errorf("从跳板机连不到 %s：%v", addr, err)
		}
		release = rel
		if jump, err := s.st.Host(h.JumpID); err == nil {
			way.via = jump.Name
		}
	} else if h.ProxyID != 0 {
		p, err := s.st.Proxy(h.ProxyID)
		if err != nil {
			return nil, nil, sshRoute{}, fatalError{err}
		}
		via = &p
	} else if !h.Direct {
		a, err := s.autoRoute()
		if err != nil {
			return nil, nil, sshRoute{}, err
		}
		if a.Enabled {
			c, err := s.chooseRoute(ctx, a, h.Host)
			if err != nil {
				return nil, nil, sshRoute{}, err
			}
			way.region = c.Country
			// 走代理时用本地解析出来的那个 IP，和查地区用的是同一个
			if via = c.proxy; via != nil && c.IP != "" {
				addr = net.JoinHostPort(c.IP, strconv.Itoa(h.Port))
			}
		}
	}
	if via != nil {
		way.via = via.Name
		pctx, stop := context.WithTimeout(ctx, proxyDialTimeout)
		var err error
		conn, err = via.dial(pctx, addr)
		stop()
		if err != nil {
			return nil, nil, sshRoute{}, err
		}
	} else if conn == nil {
		var d net.Dialer
		var err error
		if conn, err = d.DialContext(ctx, "tcp", addr); err != nil {
			return nil, nil, sshRoute{}, fmt.Errorf("连不上 %s：%v", addr, err)
		}
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	cc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	inTime := stop()
	if err == nil && inTime {
		return ssh.NewClient(cc, chans, reqs), release, way, nil
	}
	conn.Close()
	release()
	switch {
	case !inTime:
		return nil, nil, sshRoute{}, fmt.Errorf("%s 登录超时：端口通了，但 SSH 握手没完成", addr)
	case strings.Contains(err.Error(), "unable to authenticate"):
		return nil, nil, sshRoute{}, fatalError{fmt.Errorf("%s 拒绝登录：用户名、密码或密钥不对", addr)}
	case changed:
		return nil, nil, sshRoute{}, fatalError{fmt.Errorf("SSH 连不上 %s：%v", addr, err)}
	}
	return nil, nil, sshRoute{}, fmt.Errorf("SSH 连不上 %s：%v", addr, err)
}

// ping 量一次到服务器的 SSH 往返时间；超过 timeout 没回算断了。
func (c *sshConn) ping(timeout time.Duration) (time.Duration, error) {
	start := time.Now()
	ch := make(chan error, 1)
	go func() {
		_, _, err := c.client.SendRequest("keepalive@openssh.com", true, nil)
		ch <- err
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case err := <-ch:
		return time.Since(start), err
	case <-t.C:
		return 0, errors.New("服务器没有响应")
	}
}

func (s *Server) keepalive(c *sshConn) {
	t := time.NewTicker(sshKeepalive)
	defer t.Stop()
	for {
		select {
		case <-c.dead:
			return
		case <-t.C:
		}
		if _, err := c.ping(sshPingTimeout); err != nil {
			log.Printf("服务器 %d 的 SSH 连接断了: %v", c.hostID, err)
			s.drop(c)
			return
		}
		s.pool.mu.Lock()
		idle := c.users == 0 && (c.retired || time.Since(c.last) > sshIdle)
		if idle {
			s.pool.remove(c)
		}
		s.pool.mu.Unlock()
		if idle {
			s.drop(c)
			return
		}
	}
}

func (s *Server) drop(c *sshConn) {
	c.once.Do(func() {
		s.pool.mu.Lock()
		s.pool.remove(c)
		s.pool.mu.Unlock()
		close(c.dead)
		c.client.Close()
		c.releaseJump()
	})
}

// retire 让服务器现有的连接不再接新活，手上的用完就关。
func (s *Server) retire(id int64) {
	s.sftpDrop(id)
	s.pool.mu.Lock()
	defer s.pool.mu.Unlock()
	for _, c := range s.pool.conns[id] {
		c.retired = true
	}
}

func (s *Server) dropAll(id int64) {
	s.sm.forget(id)
	s.sftpDrop(id)
	s.pool.mu.Lock()
	list := append([]*sshConn(nil), s.pool.conns[id]...)
	s.pool.mu.Unlock()
	for _, c := range list {
		s.drop(c)
	}
}

func (s *Server) connected(id int64) bool {
	s.pool.mu.Lock()
	defer s.pool.mu.Unlock()
	return len(s.pool.conns[id]) > 0
}

var errNoAnswer = errors.New("服务器没有响应，网络可能断了")

func newSession(ctx context.Context, c *sshConn) (*ssh.Session, error) {
	type result struct {
		sess *ssh.Session
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		sess, err := c.client.NewSession()
		ch <- result{sess, err}
	}()
	ctx, cancel := context.WithTimeout(ctx, sshOpenTimeout)
	defer cancel()
	select {
	case r := <-ch:
		return r.sess, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.sess != nil {
				r.sess.Close()
			}
		}()
		return nil, errNoAnswer
	}
}

// openSession 开一个会话；会话关掉之后调用 release。
func (s *Server) openSession(ctx context.Context, id int64) (*ssh.Session, *sshConn, func(), error) {
	full := map[*sshConn]bool{}
	var last error
	for attempt := 0; attempt < 8; attempt++ {
		c, release, err := s.acquire(ctx, id, full)
		if err != nil {
			return nil, nil, nil, err
		}
		sess, err := newSession(ctx, c)
		if err == nil {
			c.worked.Store(true)
			return sess, c, release, nil
		}
		release()
		if errors.Is(err, errNoAnswer) {
			return nil, nil, nil, err
		}
		last = err
		var refused *ssh.OpenChannelError
		if errors.As(err, &refused) {
			if !c.worked.Load() {
				s.drop(c)
				break
			}
			full[c] = true
			continue
		}
		s.drop(c)
	}
	return nil, nil, nil, fmt.Errorf("开不了 SSH 会话：%v", last)
}

// runOn 在服务器上执行 cmd，返回标准输出和标准错误；ctx 管从连接到执行完的全过程。
func (s *Server) runOn(ctx context.Context, id int64, cmd string, stdin []byte) (string, string, error) {
	sess, _, release, err := s.openSession(ctx, id)
	if err != nil {
		return "", "", err
	}
	defer release()
	defer sess.Close()
	var out, errb lockedBuffer
	sess.Stdin = bytes.NewReader(stdin)
	sess.Stdout, sess.Stderr = &out, &errb
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		err = errors.New("SSH 执行超时")
	}
	return out.String(), errb.String(), err
}

// lockedBuffer 让超时返回时还在写的输出不会和读取撞上。
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// sftpShared 是一台服务器共用的 SFTP 会话。它坏了只重开它自己，不碰 SSH 连接。
type sftpShared struct {
	client  *sftp.Client
	sess    *ssh.Session
	release func()
	users   int
	last    time.Time
}

type sftpPool struct {
	mu    sync.Mutex
	all   map[int64]*sftpShared
	gates sync.Map
}

// sftpLease 返回服务器的 SFTP 客户端，用完调用 release。
func (s *Server) sftpLease(ctx context.Context, id int64) (*sftp.Client, func(), error) {
	g, _ := s.fp.gates.LoadOrStore(id, make(chan struct{}, 1))
	gate := g.(chan struct{})
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, errors.New("等待 SFTP 超时")
	}
	defer func() { <-gate }()

	s.fp.mu.Lock()
	f := s.fp.all[id]
	if f != nil {
		f.users++
	}
	s.fp.mu.Unlock()
	if f == nil {
		sess, _, release, err := s.openSession(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		client, err := startSFTP(ctx, sess)
		if err != nil {
			sess.Close()
			release()
			return nil, nil, fmt.Errorf("开 SFTP 失败：%v", err)
		}
		f = &sftpShared{client: client, sess: sess, release: release, users: 1, last: time.Now()}
		s.fp.mu.Lock()
		s.fp.all[id] = f
		s.fp.mu.Unlock()
		go func() {
			_ = client.Wait()
			s.fp.mu.Lock()
			if s.fp.all[id] == f {
				delete(s.fp.all, id)
			}
			s.fp.mu.Unlock()
			sess.Close()
			release()
		}()
	}
	var once sync.Once
	return f.client, func() {
		once.Do(func() {
			s.fp.mu.Lock()
			f.users--
			f.last = time.Now()
			s.fp.mu.Unlock()
		})
	}, nil
}

func startSFTP(ctx context.Context, sess *ssh.Session) (*sftp.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, sshOpenTimeout)
	defer cancel()
	in, err := sess.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := sess.StdoutPipe()
	if err != nil {
		return nil, err
	}
	type result struct {
		c   *sftp.Client
		err error
	}
	ch := make(chan result, 1)
	go func() {
		if err := sess.RequestSubsystem("sftp"); err != nil {
			ch <- result{nil, err}
			return
		}
		c, err := sftp.NewClientPipe(out, in, sftp.UseConcurrentWrites(true))
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-ctx.Done():
		return nil, errNoAnswer
	}
}

// sftpDrop 让之后的文件操作重开 SFTP；正在传的文件继续用旧的，传完由 sftpReap 收掉。
func (s *Server) sftpDrop(id int64) {
	s.fp.mu.Lock()
	f := s.fp.all[id]
	delete(s.fp.all, id)
	s.fp.mu.Unlock()
	if f == nil {
		return
	}
	go func() {
		for {
			s.fp.mu.Lock()
			busy := f.users > 0
			s.fp.mu.Unlock()
			if !busy {
				f.client.Close()
				return
			}
			time.Sleep(time.Second)
		}
	}()
}

// sftpReap 关掉空闲的 SFTP 会话，它占着的 SSH 连接才能跟着空闲关闭。
func (s *Server) sftpReap() {
	for range time.Tick(time.Minute) {
		var idle []*sftpShared
		s.fp.mu.Lock()
		for id, f := range s.fp.all {
			if f.users == 0 && time.Since(f.last) > sshIdle {
				delete(s.fp.all, id)
				idle = append(idle, f)
			}
		}
		s.fp.mu.Unlock()
		for _, f := range idle {
			f.client.Close()
		}
	}
}
