// Package proxydial 经过 SOCKS5 或 HTTP（CONNECT）代理连 TCP。面板连服务器、客户端连面板都用它。
package proxydial

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strings"

	"golang.org/x/net/proxy"
)

const (
	SOCKS5 = "socks5"
	HTTP   = "http"
)

var ErrAuth = errors.New("代理的用户名或密码不对")

// Dial 让 kind 类型的代理 via（地址:端口）去连 addr；域名交给代理解析。
func Dial(ctx context.Context, kind, via, user, password, addr string) (net.Conn, error) {
	if kind == SOCKS5 {
		var auth *proxy.Auth
		if user != "" || password != "" {
			auth = &proxy.Auth{User: user, Password: password}
		}
		d, err := proxy.SOCKS5("tcp", via, auth, &net.Dialer{})
		if err != nil {
			return nil, err
		}
		conn, err := d.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
		if err != nil && strings.Contains(err.Error(), "authentication") {
			return nil, ErrAuth
		}
		return conn, err
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", via)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := &http.Request{Method: http.MethodConnect, Host: addr, Header: http.Header{}}
	head := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
	if user != "" || password != "" {
		head += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password)) + "\r\n"
	}
	br := bufio.NewReader(conn)
	var resp *http.Response
	if _, err = conn.Write([]byte(head + "\r\n")); err == nil {
		resp, err = http.ReadResponse(br, req)
	}
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusProxyAuthRequired:
		err = ErrAuth
	case resp.StatusCode/100 != 2:
		err = errors.New("代理回答 " + resp.Status)
	default:
		return &bufferedConn{Conn: conn, br: br}, nil
	}
	conn.Close()
	return nil, err
}

// bufferedConn 先交出读代理应答时多读进来的数据（SSH 服务端会抢先发版本号）。
type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.br.Read(b) }
