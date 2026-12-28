package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"kshell/internal/link"
)

// 图形界面：在 127.0.0.1 的随机端口上开一个只给自己用的网页，用浏览器的应用窗口打开。
// 关掉窗口后客户端继续在后台跑，点托盘图标或者再打开一次程序就回到窗口。打开窗口的地址里带一个只能用
// 一次的口令，换成 cookie 之后才能操作；本机别的程序和网页都进不来。

//go:embed ui
var uiFS embed.FS

const logKeep = 200

// config 存在用户的配置目录里（600），里面有令牌和代理密码。
type config struct {
	URL     string     `json:"url"`
	Token   string     `json:"token"`
	LAN     bool       `json:"lan"`
	Proxy   link.Proxy `json:"proxy"`
	Connect bool       `json:"connect"` // 下次打开时自动连
}

// instance 记在 instance.json 里：再次打开程序时凭它找到正在跑的那个。
type instance struct {
	Addr   string `json:"addr"`
	Secret string `json:"secret"`
}

type ui struct {
	dir  string
	addr string
	self instance
	quit context.CancelFunc
	open func(url string) error

	op     sync.Mutex // 连接、断开一次只做一个
	mu     sync.Mutex
	keys   map[string]time.Time // 还没用过的一次性口令
	cookie string
	cfg    config
	client *link.Client
	stop   func() // 停掉 client 并等它停完
	log    []string
}

func configDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "kshell-client")
	return dir, os.MkdirAll(dir, 0o700)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// runUI 打开界面并一直运行到用户退出；已经有一个在跑就只打开它的窗口。background 是开机时
// 那样只在后台跑，不打开窗口。
func runUI(ctx context.Context, open func(url string) error, background, tray bool) error {
	dir, err := configDir()
	if err != nil {
		return fmt.Errorf("找不到放设置的文件夹：%w", err)
	}
	file := filepath.Join(dir, "instance.json")
	var old instance
	if readJSON(file, &old) == nil {
		if url, err := old.window(); err == nil {
			if background {
				return nil
			}
			return open(url)
		}
	}

	ctx, quit := context.WithCancel(ctx)
	defer quit()
	u := &ui{dir: dir, quit: quit, open: open, keys: map[string]time.Time{}, cookie: rand.Text(), cfg: config{Proxy: link.Proxy{Kind: link.NoProxy}}}
	if err := readJSON(u.file(), &u.cfg); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("读不了 %s：%w", u.file(), err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	u.addr = ln.Addr().String()
	u.self = instance{u.addr, rand.Text()}
	if err := writeFile(file, u.self); err != nil {
		ln.Close()
		return err
	}
	defer os.Remove(file)
	srv := &http.Server{Handler: u.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	if u.cfg.Connect {
		if err := u.start(); err != nil {
			u.logf("%v", err)
		}
	}
	defer u.halt()
	if err := fixAutostart(); err != nil {
		u.logf("开机自动启动没更新：%v", err)
	}
	if tray {
		defer u.startTray()()
	}
	if !background {
		if err := open(u.window()); err != nil {
			return err
		}
	}
	<-ctx.Done()
	stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(stop)
	return nil
}

// window 问正在跑的那个要一个打开窗口的地址。
func (i instance) window() (string, error) {
	req, err := http.NewRequest(http.MethodPost, "http://"+i.Addr+"/window", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+i.Secret)
	c := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}} // 不走代理
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1000))
	if err != nil || resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(b), "http://"+i.Addr+"/") {
		return "", errors.New("不是正在运行的客户端")
	}
	return string(b), nil
}

func (u *ui) file() string { return filepath.Join(u.dir, "config.json") }

func (u *ui) window() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	for k, t := range u.keys {
		if time.Since(t) > 10*time.Minute {
			delete(u.keys, k)
		}
	}
	k := rand.Text()
	u.keys[k] = time.Now()
	return "http://" + u.addr + "/?k=" + k
}

// cookieName 带上端口：cookie 不分端口，免得和本机别的网页混了。
func (u *ui) cookieName() string {
	_, port, _ := net.SplitHostPort(u.addr)
	return "kshell_client_" + port
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (u *ui) routes() http.Handler {
	static, err := fs.Sub(uiFS, "ui")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(static)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if k := r.URL.Query().Get("k"); k != "" {
			u.mu.Lock()
			t, ok := u.keys[k]
			delete(u.keys, k)
			u.mu.Unlock()
			if ok && time.Since(t) < 10*time.Minute {
				http.SetCookie(w, &http.Cookie{Name: u.cookieName(), Value: u.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			}
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/state", u.state)
	mux.HandleFunc("POST /api/connect", u.connect)
	mux.HandleFunc("POST /api/disconnect", u.disconnect)
	mux.HandleFunc("POST /api/autostart", u.autostart)
	mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]bool{"ok": true})
		u.quit()
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
		if r.Host != u.addr { // 别的域名指到 127.0.0.1 也不认
			http.Error(w, "地址不对", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/window" {
			if r.Method != http.MethodPost || !same(r.Header.Get("Authorization"), "Bearer "+u.self.Secret) {
				http.Error(w, "", http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, u.window())
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			c, err := r.Cookie(u.cookieName())
			if err != nil || !same(c.Value, u.cookie) {
				refuse(w, http.StatusUnauthorized, "这个窗口已经失效，再打开一次 kshell-client")
				return
			}
			if r.Method != http.MethodGet && (r.Header.Get("Origin") != "http://"+u.addr || r.Header.Get("X-Requested-With") != "kshell-client") {
				refuse(w, http.StatusForbidden, "请求来源不对")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// state 不带令牌和密码，只说有没有存。
func (u *ui) state(w http.ResponseWriter, _ *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := link.Status{}
	if u.client != nil {
		st = u.client.Status()
	}
	proxy := u.cfg.Proxy
	proxy.Password = ""
	answer(w, map[string]any{
		"version": version, "autostart": autostartOn(), "running": u.client != nil, "status": st, "log": u.log,
		"url": u.cfg.URL, "lan": u.cfg.LAN, "proxy": proxy,
		"has_token": u.cfg.Token != "", "has_password": u.cfg.Proxy.Password != "",
	})
}

func (u *ui) connect(w http.ResponseWriter, r *http.Request) {
	var next config
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&next); err != nil {
		refuse(w, http.StatusBadRequest, "请求格式不对")
		return
	}
	u.op.Lock()
	defer u.op.Unlock()
	next.Connect = true
	next.URL, next.Token = strings.TrimSpace(next.URL), strings.TrimSpace(next.Token)
	p := &next.Proxy
	p.Addr, p.User = strings.TrimSpace(p.Addr), strings.TrimSpace(p.User)
	if p.Kind == link.NoProxy {
		*p = link.Proxy{Kind: link.NoProxy}
	}
	u.mu.Lock()
	old := u.cfg
	u.mu.Unlock()
	next.Token = cmp.Or(next.Token, old.Token)
	// 存着的密码只给原来那个代理用
	if p.User == "" {
		p.Password = ""
	} else if o := old.Proxy; p.Password == "" && p.Kind == o.Kind && p.Addr == o.Addr && p.User == o.User {
		p.Password = o.Password
	}
	if _, err := next.client(); err != nil {
		refuse(w, http.StatusBadRequest, err.Error())
		return
	}
	u.halt()
	if err := u.save(next); err != nil {
		refuse(w, http.StatusInternalServerError, "设置存不下来："+err.Error())
		return
	}
	if err := u.start(); err != nil {
		refuse(w, http.StatusBadRequest, err.Error())
		return
	}
	answer(w, map[string]bool{"ok": true})
}

func (u *ui) disconnect(w http.ResponseWriter, _ *http.Request) {
	if err := u.setRunning(false); err != nil {
		refuse(w, http.StatusInternalServerError, err.Error())
		return
	}
	answer(w, map[string]bool{"ok": true})
}

func (u *ui) autostart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
		refuse(w, http.StatusBadRequest, "请求格式不对")
		return
	}
	if err := setAutostart(body.On); err != nil {
		refuse(w, http.StatusInternalServerError, "开机自动启动改不了："+err.Error())
		return
	}
	answer(w, map[string]bool{"ok": true})
}

// setRunning 用存着的设置连上或者断开，下次打开也照这样。
func (u *ui) setRunning(on bool) error {
	u.op.Lock()
	defer u.op.Unlock()
	u.mu.Lock()
	next := u.cfg
	u.mu.Unlock()
	if on {
		if err := u.start(); err != nil {
			return err
		}
	} else {
		u.halt()
		u.logf("已断开")
	}
	next.Connect = on
	if err := u.save(next); err != nil {
		return fmt.Errorf("设置存不下来：%w", err)
	}
	return nil
}

func (u *ui) save(next config) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := writeFile(u.file(), next); err != nil {
		return err
	}
	u.cfg = next
	return nil
}

func (c config) client() (*link.Client, error) {
	if c.URL == "" || c.Token == "" {
		return nil, errors.New("填上面板地址和令牌")
	}
	addr, err := link.ParseURL(c.URL)
	if err != nil {
		return nil, err
	}
	token, err := link.ParseToken(c.Token)
	if err != nil {
		return nil, err
	}
	return newClient(addr, token, c.LAN, c.Proxy), c.Proxy.Check()
}

func (u *ui) start() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.client != nil {
		return nil
	}
	c, err := u.cfg.client()
	if err != nil {
		return err
	}
	c.Logf = u.logf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	u.client = c
	u.stop = func() {
		cancel()
		<-done
	}
	return nil
}

func (u *ui) halt() {
	u.mu.Lock()
	stop := u.stop
	u.client, u.stop = nil, nil
	u.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (u *ui) logf(format string, args ...any) {
	line := time.Now().Format("01-02 15:04:05 ") + fmt.Sprintf(format, args...)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.log = append(u.log, line)
	if len(u.log) > logKeep {
		u.log = append([]string(nil), u.log[len(u.log)-logKeep:]...)
	}
}
