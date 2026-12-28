package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"kshell/internal/link"
)

// 编译出真正的客户端来跑，对面是一个最小的面板；两个方向各传一遍数据。
func TestClient(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "kshell-client.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("编译失败: %v\n%s", err, out)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	token, err := link.NewToken(key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}

	peers := make(chan *link.Peer, 1)
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ws.SetReadLimit(-1)
		nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
		p, _, info, err := link.Accept(nc, ws.CloseNow, key, func(secret string) (int64, error) {
			if secret != token.Secret {
				return 0, errors.New("令牌不对")
			}
			return 1, nil
		})
		if err != nil {
			return
		}
		t.Logf("连上: %+v", info)
		peers <- p
		<-p.Done()
	}))
	defer panel.Close()

	cmd := exec.Command(exe, "-lan", panel.URL, token.String())
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	var p *link.Peer
	select {
	case p = <-peers:
	case <-time.After(30 * time.Second):
		t.Fatal("客户端没连上")
	}

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	in, err := p.Listen(1, addr)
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
