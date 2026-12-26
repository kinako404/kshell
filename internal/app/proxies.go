package app

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// 代理：连服务器时可以经过保存好的 SOCKS5 或 HTTP（CONNECT）代理。密码加密存放，
// 接口只说有没有存。

const (
	proxySOCKS5 = "socks5"
	proxyHTTP   = "http"
)

type Proxy struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	HasPassword bool   `json:"has_password"`

	password string
}

const proxiesSchema = `
CREATE TABLE IF NOT EXISTS proxies (
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, kind TEXT NOT NULL,
	host TEXT NOT NULL, port INTEGER NOT NULL, user TEXT NOT NULL, password BLOB
);
`

// migrateHosts 给旧库的 hosts 加上后来才有的列。
func migrateHosts(db *sql.DB) error {
	for _, c := range [][2]string{{"proxy_id", "INTEGER NOT NULL DEFAULT 0"}, {"direct", "INTEGER NOT NULL DEFAULT 0"},
		{"agent", "INTEGER NOT NULL DEFAULT 0"}, {"agent_dir", "TEXT NOT NULL DEFAULT ''"}, {"tags", "TEXT NOT NULL DEFAULT ''"}} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('hosts') WHERE name = ?`, c[0]).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE hosts ADD COLUMN ` + c[0] + ` ` + c[1]); err != nil {
			return err
		}
	}
	return nil
}

const proxyCols = `id, name, kind, host, port, user, password`

func (s *Store) scanProxy(sc interface{ Scan(...any) error }) (Proxy, error) {
	var p Proxy
	var enc []byte
	if err := sc.Scan(&p.ID, &p.Name, &p.Kind, &p.Host, &p.Port, &p.User, &enc); err != nil {
		return p, err
	}
	p.HasPassword = len(enc) > 0
	var err error
	p.password, err = s.box.open("proxy.password", enc)
	return p, err
}

func (s *Store) Proxies() ([]Proxy, error) {
	rs, err := s.db.Query(`SELECT ` + proxyCols + ` FROM proxies ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Proxy{}
	for rs.Next() {
		p, err := s.scanProxy(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rs.Err()
}

func (s *Store) Proxy(id int64) (Proxy, error) {
	p, err := s.scanProxy(s.db.QueryRow(`SELECT `+proxyCols+` FROM proxies WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, errors.New("代理不存在")
	}
	return p, err
}

// dial 经过代理连到 addr。
func (p Proxy) dial(ctx context.Context, addr string) (net.Conn, error) {
	via := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	fail := func(err error) error { return fmt.Errorf("经代理“%s”连不到 %s：%w", p.Name, addr, err) }
	if p.Kind == proxySOCKS5 {
		var auth *proxy.Auth
		if p.User != "" || p.password != "" {
			auth = &proxy.Auth{User: p.User, Password: p.password}
		}
		d, err := proxy.SOCKS5("tcp", via, auth, &net.Dialer{})
		if err != nil {
			return nil, fail(err)
		}
		conn, err := d.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
		if err != nil {
			if strings.Contains(err.Error(), "authentication") {
				return nil, fatalError{fail(errors.New("代理的用户名或密码不对"))}
			}
			return nil, fail(err)
		}
		return conn, nil
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", via)
	if err != nil {
		return nil, fail(err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := &http.Request{Method: http.MethodConnect, Host: addr, Header: http.Header{}}
	head := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
	if p.User != "" || p.password != "" {
		head += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(p.User+":"+p.password)) + "\r\n"
	}
	br := bufio.NewReader(conn)
	var resp *http.Response
	if _, err = conn.Write([]byte(head + "\r\n")); err == nil {
		resp, err = http.ReadResponse(br, req)
	}
	if err != nil {
		conn.Close()
		return nil, fail(err)
	}
	switch {
	case resp.StatusCode == http.StatusProxyAuthRequired:
		conn.Close()
		return nil, fatalError{fail(errors.New("代理的用户名或密码不对"))}
	case resp.StatusCode/100 != 2:
		conn.Close()
		return nil, fail(errors.New("代理回答 " + resp.Status))
	}
	return &bufferedConn{Conn: conn, br: br}, nil
}

// bufferedConn 先交出读代理应答时多读进来的数据（SSH 服务端会抢先发版本号）。
type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.br.Read(b) }

func (s *Server) listProxies(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.Proxies()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"proxies": list})
}

// saveProxy 新建，或者（带 id）修改；password 不带 = 保留原来的。
func (s *Server) saveProxy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Proxy
		Password *string `json:"password"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", msg) }
	p := body.Proxy
	p.ID = 0
	if r.PathValue("id") != "" {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		old, err := s.st.Proxy(id)
		if err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
		p.ID, p.password = id, old.password
	}
	if body.Password != nil {
		p.password = *body.Password
	}
	p.Host = strings.Trim(strings.TrimSpace(p.Host), "[]")
	p.User = strings.TrimSpace(p.User)
	p.Name = truncRunes(strings.TrimSpace(p.Name), 60)
	switch {
	case p.Kind != proxySOCKS5 && p.Kind != proxyHTTP:
		bad("代理类型只能是 SOCKS5 或 HTTP")
		return
	case p.Host == "" || strings.ContainsAny(p.Host, " \t\r\n/@"):
		bad("地址要填 IP 或域名")
		return
	case p.Port < 1 || p.Port > 65535:
		bad("端口要在 1 到 65535 之间")
		return
	}
	if p.User == "" {
		p.password = ""
	}
	if p.Name == "" {
		p.Name = net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	}
	enc, err := s.st.box.seal("proxy.password", p.password)
	if err != nil {
		s.fail(w, err)
		return
	}
	if p.ID != 0 {
		_, err = s.st.db.Exec(`UPDATE proxies SET name=?, kind=?, host=?, port=?, user=?, password=? WHERE id=?`, p.Name, p.Kind, p.Host, p.Port, p.User, enc, p.ID)
	} else {
		var res sql.Result
		if res, err = s.st.db.Exec(`INSERT INTO proxies (name, kind, host, port, user, password) VALUES (?,?,?,?,?,?)`, p.Name, p.Kind, p.Host, p.Port, p.User, enc); err == nil {
			p.ID, err = res.LastInsertId()
		}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	p.HasPassword = p.password != ""
	writeJSON(w, map[string]any{"proxy": p})
}

func (s *Server) deleteProxy(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	hosts, err := s.st.Hosts()
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, h := range hosts {
		if h.ProxyID == id {
			writeError(w, http.StatusConflict, "IN_USE", fmt.Sprintf("“%s”还在用这个代理，先改掉那边", h.Name))
			return
		}
	}
	a, err := s.autoRoute()
	if err != nil {
		s.fail(w, err)
		return
	}
	used := a.Default == id
	for _, x := range a.Rules {
		used = used || x.ProxyID == id
	}
	if used {
		writeError(w, http.StatusConflict, "IN_USE", "设置里的傻瓜跳板还在用这个代理，先改掉那边")
		return
	}
	if _, err := s.st.db.Exec(`DELETE FROM proxies WHERE id = ?`, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// proxyDialTimeout 是连代理加上让它连出去的时限，留出时间给后面的 SSH 握手。
const proxyDialTimeout = 18 * time.Second
