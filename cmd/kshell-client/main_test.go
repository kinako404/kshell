package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"kshell/internal/link"
)

type panel struct {
	*httptest.Server
	token link.Token
	peers chan *link.Peer
}

// newPanel 是一个最小的面板。
func newPanel(t *testing.T) *panel {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	p := &panel{peers: make(chan *link.Peer, 1)}
	if p.token, err = link.NewToken(key.PublicKey()); err != nil {
		t.Fatal(err)
	}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ws.SetReadLimit(-1)
		nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
		peer, _, info, err := link.Accept(nc, ws.CloseNow, key, func(secret string) (int64, error) {
			if secret != p.token.Secret {
				return 0, errors.New("令牌不对")
			}
			return 1, nil
		})
		if err != nil {
			return
		}
		t.Logf("连上: %+v", info)
		p.peers <- peer
		<-peer.Done()
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *panel) wait(t *testing.T) *link.Peer {
	t.Helper()
	select {
	case peer := <-p.peers:
		return peer
	case <-time.After(30 * time.Second):
		t.Fatal("客户端没连上")
		return nil
	}
}

func build(t *testing.T) string {
	exe := filepath.Join(t.TempDir(), "kshell-client.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("编译失败: %v\n%s", err, out)
	}
	return exe
}

func run(t *testing.T, cmd *exec.Cmd) {
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
}

// 编译出真正的客户端来跑，两个方向各传一遍数据。
func TestClient(t *testing.T) {
	srv := newPanel(t)
	run(t, exec.Command(build(t), "-lan", "-proxy", "none", srv.URL, srv.token.String()))
	p := srv.wait(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	in, err := p.Listen(1, addr, "测试")
	if err != nil {
		t.Fatal(err)
	}
	go echo(in)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, "入口", c)
	in.Close()
	if c, err := net.Dial("tcp", addr); err == nil {
		c.Close()
		t.Error("关掉转发后端口还开着")
	}

	lan, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lan.Close()
	go echo(lan)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if c, err = p.Dial(ctx, lan.Addr().String()); err != nil {
		t.Fatal(err)
	}
	roundTrip(t, "出口", c)
}

// newProxy 是要用户名 u、密码 p 的代理，SOCKS5 和 HTTP 都认；used 数它转了几条。
func newProxy(t *testing.T) (addr string, used *atomic.Int32) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	used = new(atomic.Int32)
	serve := func(c net.Conn) {
		defer c.Close()
		br := bufio.NewReader(c)
		first, err := br.Peek(1)
		if err != nil {
			return
		}
		var target, ok string
		if first[0] == 5 {
			b := make([]byte, 256)
			_, _ = io.ReadFull(br, b[:2])
			_, _ = io.ReadFull(br, b[:b[1]])
			_, _ = c.Write([]byte{5, 2})
			_, _ = io.ReadFull(br, b[:5])
			if string(b[:5]) != "\x01\x01u\x01p" {
				_, _ = c.Write([]byte{1, 1})
				return
			}
			_, _ = c.Write([]byte{1, 0})
			_, _ = io.ReadFull(br, b[:4])
			host := ""
			if b[3] == 1 {
				_, _ = io.ReadFull(br, b[:4])
				host = net.IP(b[:4]).String()
			} else {
				_, _ = io.ReadFull(br, b[:1])
				n := int(b[0])
				_, _ = io.ReadFull(br, b[:n])
				host = string(b[:n])
			}
			_, _ = io.ReadFull(br, b[:2])
			target, ok = net.JoinHostPort(host, strconv.Itoa(int(b[0])<<8|int(b[1]))), "\x05\x00\x00\x01\x00\x00\x00\x00\x00\x00"
		} else {
			r, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			if r.Header.Get("Proxy-Authorization") != "Basic dTpw" {
				_, _ = io.WriteString(c, "HTTP/1.1 407 Auth\r\nContent-Length: 0\r\n\r\n")
				return
			}
			target, ok = r.Host, "HTTP/1.1 200 OK\r\n\r\n"
		}
		up, err := net.Dial("tcp", target)
		if err != nil {
			return
		}
		defer up.Close()
		used.Add(1)
		_, _ = io.WriteString(c, ok)
		go func() {
			_, _ = io.Copy(up, br)
			up.Close()
		}()
		_, _ = io.Copy(c, up)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return ln.Addr().String(), used
}

func TestProxy(t *testing.T) {
	exe := build(t)
	addr, used := newProxy(t)
	for _, kind := range []string{"socks5", "http"} {
		srv := newPanel(t)
		before := used.Load()
		cmd := exec.Command(exe, srv.URL, srv.token.String())
		cmd.Env = append(os.Environ(), "KSHELL_PROXY="+kind+"://u:p@"+addr)
		run(t, cmd)
		srv.wait(t)
		if used.Load() == before {
			t.Errorf("%s: 没有经过代理", kind)
		}
	}
	for _, bad := range []string{"ftp://a:1", "socks5://a", "socks5://a:99999", "a:1"} {
		if _, err := link.ParseProxy(bad); err == nil {
			t.Errorf("%s 应该报错", bad)
		}
	}
}

// 走一遍界面：开窗口的地址、权限、连接、改设置、断开、单实例、退出。
func TestWindow(t *testing.T) {
	exe, home := build(t), t.TempDir()
	env := append(os.Environ(), "XDG_CONFIG_HOME="+home, "AppData="+home, "HOME="+home, "KSHELL_URL=", "KSHELL_TOKEN=")
	launch := func() (*exec.Cmd, string) {
		cmd := exec.Command(exe, "-no-browser")
		cmd.Env = env
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		run(t, cmd)
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return cmd, strings.TrimSpace(line)
	}
	first, window := launch()
	base := window[:strings.Index(window, "/?k=")]
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: 20 * time.Second}
	call := func(c *http.Client, method, path, body string, header ...string) (int, string) {
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", base)
		req.Header.Set("X-Requested-With", "kshell-client")
		for i := 0; i < len(header); i += 2 {
			if req.Header.Set(header[i], header[i+1]); header[i] == "Host" {
				req.Host = header[i+1]
			}
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	want := func(name string, code int, wantCode int) {
		t.Helper()
		if code != wantCode {
			t.Errorf("%s: 返回 %d，应为 %d", name, code, wantCode)
		}
	}
	open := func(c *http.Client, url string) {
		resp, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	open(browser, window)
	code, _ := call(browser, "GET", "/api/state", "")
	want("打开窗口", code, 200)
	jar2, _ := cookiejar.New(nil)
	other := &http.Client{Jar: jar2}
	open(other, window)
	code, _ = call(other, "GET", "/api/state", "")
	want("口令用第二次", code, 401)
	code, _ = call(browser, "GET", "/api/state", "", "Host", "evil.example")
	want("别的域名", code, 403)
	code, _ = call(browser, "POST", "/api/quit", "{}", "Origin", "http://evil.example")
	want("别的网页", code, 403)
	code, _ = call(browser, "POST", "/window", "")
	want("没有口令要窗口", code, 403)

	srv := newPanel(t)
	addr, used := newProxy(t)
	settings := func(token, password string) string {
		b, _ := json.Marshal(config{URL: srv.URL, Token: token, Proxy: link.Proxy{Kind: "socks5", Addr: addr, User: "u", Password: password}})
		return string(b)
	}
	code, _ = call(browser, "POST", "/api/connect", settings("abc", "p"))
	want("坏令牌", code, 400)
	code, _ = call(browser, "POST", "/api/connect", settings(srv.token.String(), "wrong"))
	want("代理密码错", code, 200)
	eventually(t, "提示代理密码不对", func() bool {
		_, s := call(browser, "GET", "/api/state", "")
		return strings.Contains(s, "代理的用户名或密码不对")
	})
	code, _ = call(browser, "POST", "/api/connect", settings("", "p"))
	want("只改密码", code, 200)
	peer := srv.wait(t)
	ln, err := peer.Listen(1, "127.0.0.1:0", "数据库 127.0.0.1:3306")
	if err != nil {
		t.Fatal(err)
	}
	go echo(ln)
	_, state := call(browser, "GET", "/api/state", "")
	if !strings.Contains(state, `"online":true`) || !strings.Contains(state, "数据库 127.0.0.1:3306") || used.Load() == 0 {
		t.Errorf("状态不对: %s", state)
	}
	if strings.Contains(state, srv.token.Secret) || strings.Contains(state, `"password":"p"`) {
		t.Error("状态里带出了令牌或密码")
	}

	_, again := launch() // 再打开一次：回到同一个程序
	if !strings.HasPrefix(again, base+"/?k=") || again == window {
		t.Errorf("第二次打开得到 %s", again)
	}
	open(other, again)
	code, _ = call(other, "GET", "/api/state", "")
	want("第二个窗口", code, 200)

	code, _ = call(browser, "POST", "/api/disconnect", "{}")
	want("断开", code, 200)
	select {
	case <-peer.Done():
	case <-time.After(10 * time.Second):
		t.Error("点了断开还连着")
	}
	code, _ = call(browser, "POST", "/api/connect", settings("", ""))
	want("用存着的令牌和密码重连", code, 200)
	srv.wait(t)
	code, _ = call(browser, "POST", "/api/quit", "{}")
	want("退出", code, 200)
	done := make(chan error, 1)
	go func() { done <- first.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("退出时出错: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("点了退出还在跑")
	}
	_, window = launch() // 重新打开会自动连上
	if strings.HasPrefix(window, base+"/") {
		t.Error("地址没有换")
	}
	srv.wait(t)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("没等到：%s", what)
}

// echo 收完整条连接再原样发回，顺便检查半关闭。
func echo(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			b, _ := io.ReadAll(c)
			_, _ = c.Write(b)
		}()
	}
}

func roundTrip(t *testing.T, name string, c net.Conn) {
	t.Helper()
	stop := time.AfterFunc(30*time.Second, func() { c.Close() })
	defer stop.Stop()
	defer c.Close()
	want := make([]byte, 3<<20)
	_, _ = rand.Read(want)
	if _, err := c.Write(want); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	got, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s: 收到 %d 字节，应为 %d，%v", name, len(got), len(want), err)
	}
}
