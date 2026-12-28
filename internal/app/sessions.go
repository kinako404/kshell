package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

func migrateSessions(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var old bool
	if err := tx.QueryRow(`SELECT count(*) > 0 AND count(*) FILTER (WHERE name='last_seen')=0 FROM pragma_table_info('sessions')`).Scan(&old); err != nil {
		return err
	}
	if old { // 旧会话没有来源和传输信息，升级时要求重新登录。
		if _, err := tx.Exec(`DROP TABLE sessions`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS sessions (
		id INTEGER PRIMARY KEY AUTOINCREMENT, token_hash TEXT NOT NULL UNIQUE, created INTEGER NOT NULL,
		last_seen INTEGER NOT NULL, ip TEXT NOT NULL, device TEXT NOT NULL, secure INTEGER NOT NULL)`); err != nil {
		return err
	}
	return tx.Commit()
}

type source struct {
	IP     string `json:"ip"`
	Secure bool   `json:"secure"`
	Proxy  bool   `json:"proxy"`
}

// requestSource 找出是谁在访问。只信本机和 -trust-proxy 里的反向代理，并且只取紧邻它的
// 上一跳；上一跳是 Cloudflare 时（要写明 cloudflare）用它报来的访客地址。
func requestSource(r *http.Request) source {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return source{Secure: r.TLS != nil}
	}
	ip := peer.Addr().Unmap()
	s := source{IP: ip.String(), Secure: r.TLS != nil}
	if !ip.IsLoopback() && !inNets(trusted.nets, ip) {
		return s
	}
	chain := r.Header.Values("X-Forwarded-For")
	proto := r.Header.Values("X-Forwarded-Proto")
	if len(chain) == 0 && len(proto) == 0 {
		return s
	}
	if len(chain) == 0 || len(proto) != 1 || (proto[0] != "http" && proto[0] != "https") {
		return source{}
	}
	last := chain[len(chain)-1]
	client, err := netip.ParseAddr(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:]))
	if err != nil || client.Zone() != "" {
		return source{}
	}
	client = client.Unmap()
	if trusted.cloudflare && inNets(cloudflareNets, client) {
		visitor := r.Header.Values("CF-Connecting-IP")
		if len(visitor) != 1 {
			return source{}
		}
		if client, err = netip.ParseAddr(visitor[0]); err != nil || client.Zone() != "" {
			return source{}
		}
		client = client.Unmap()
	}
	return source{IP: client.String(), Proxy: true, Secure: proto[0] == "https"}
}

func deviceName(r *http.Request) string {
	ua := r.UserAgent()
	match := func(def string, names ...string) string {
		for i := 0; i < len(names); i += 2 {
			if strings.Contains(ua, names[i]) {
				return names[i+1]
			}
		}
		return def
	}
	return match("其它客户端", "Edg/", "Edge", "Firefox/", "Firefox", "Chrome/", "Chrome", "Safari/", "Safari") + " · " +
		match("未知系统", "Android", "Android", "iPhone", "iOS", "iPad", "iPadOS", "Windows", "Windows", "Macintosh", "macOS", "Linux", "Linux")
}

type policy struct {
	Allow     string `json:"allow"`
	HTTPSOnly bool   `json:"https_only"`
	Idle      int    `json:"idle_minutes"`
	Hours     int    `json:"hours"`
}

type loginConfig struct {
	Policy   policy
	Locked   bool
	TOTP     []byte
	Step     int64
	Recovery []string
}

type queryer interface {
	QueryRow(string, ...any) *sql.Row
}

func loginSettings(db queryer) (loginConfig, error) {
	cfg := loginConfig{Policy: policy{Idle: 30, Hours: 24}}
	_, err := getSetting(db, "login_security", &cfg)
	return cfg, err
}

func setInTx(tx *sql.Tx, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO settings (k,v) VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, key, string(b))
	return err
}

func network(s string) (netip.Prefix, error) {
	if addr, err := netip.ParseAddr(s); err == nil && addr.Zone() == "" {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	return netip.ParsePrefix(s)
}

func (p policy) permits(src source) bool {
	if src.IP == "" || p.HTTPSOnly && !src.Secure {
		return false
	}
	if p.Allow == "" {
		return true
	}
	ip, err := netip.ParseAddr(src.IP)
	if err != nil {
		return false
	}
	for _, s := range strings.Fields(p.Allow) {
		if n, err := network(s); err == nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

func (p policy) cutoffs() (int64, int64) {
	now := time.Now().Unix()
	idle := int64(0)
	if p.Idle > 0 {
		idle = now - int64(p.Idle)*60
	}
	return now - int64(p.Hours)*3600, idle
}

func loginCookie(src source, token string, seconds int) *http.Cookie {
	name := "kshell_session"
	if src.Secure {
		name = "__Host-kshell_session"
	}
	return &http.Cookie{Name: name, Value: token, Path: "/", HttpOnly: true, Secure: src.Secure, SameSite: http.SameSiteStrictMode, MaxAge: seconds}
}

func sessionKey(r *http.Request) string {
	cookie, err := r.Cookie(loginCookie(requestSource(r), "", 0).Name)
	if err != nil || len(cookie.Value) != 64 {
		return ""
	}
	return tokenHash(cookie.Value)
}

func validSession(db queryer, cfg loginConfig, src source, key string) bool {
	return sessionRemaining(db, cfg, src, key) > 0
}

func sessionRemaining(db queryer, cfg loginConfig, src source, key string) int64 {
	if cfg.Locked || !cfg.Policy.permits(src) || key == "" {
		return 0
	}
	var created, seen int64
	if err := db.QueryRow(`SELECT created,last_seen FROM sessions WHERE token_hash=? AND secure=?`, key, src.Secure).Scan(&created, &seen); err != nil {
		return 0
	}
	start, idle := cfg.Policy.cutoffs()
	if idle == 0 {
		return created - start
	}
	return min(created-start, seen-idle)
}

func issueSession(tx *sql.Tx, r *http.Request, p policy) (*http.Cookie, error) {
	created, seen := p.cutoffs()
	if _, err := tx.Exec(`DELETE FROM sessions WHERE created<=? OR last_seen<=?`, created, seen); err != nil {
		return nil, err
	}
	var raw [32]byte
	rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	src := requestSource(r)
	now := time.Now().Unix()
	_, err := tx.Exec(`INSERT INTO sessions(token_hash,created,last_seen,ip,device,secure) VALUES(?,?,?,?,?,?)`, tokenHash(token), now, now, src.IP, deviceName(r), src.Secure)
	return loginCookie(src, token, p.Hours*3600), err
}

type execer interface {
	Exec(string, ...any) (sql.Result, error)
}

func recordEvent(db execer, r *http.Request, kind string) error {
	ip, name := "", "本机命令行"
	if r != nil {
		ip, name = requestSource(r).IP, deviceName(r)
	}
	_, err := db.Exec(`INSERT INTO login_events(at,kind,ip,device) VALUES(?,?,?,?)`, time.Now().Unix(), kind, ip, name)
	return err
}

type loginEvent struct {
	ID     int64  `json:"id"`
	At     int64  `json:"at"`
	Kind   string `json:"kind"`
	IP     string `json:"ip"`
	Device string `json:"device"`
}

func (a *Auth) session(w http.ResponseWriter, r *http.Request) {
	cfg, err := loginSettings(a.st.db)
	if err != nil {
		authError(w)
		return
	}
	hash, err := a.passwordHash()
	if err != nil {
		authError(w)
		return
	}
	src := requestSource(r)
	remaining := sessionRemaining(a.st.db, cfg, src, sessionKey(r))
	out := map[string]any{"logged_in": remaining > 0, "password_set": hash != "", "totp": len(cfg.TOTP) > 0, "secure": src.Secure, "locked": cfg.Locked, "restricted": !cfg.Policy.permits(src)}
	if remaining > 0 {
		out["expires_in"] = remaining
		out["notice"] = latestNotice(a.st.db)
	}
	writeJSON(w, out)
}

func latestNotice(db queryer) *loginEvent {
	var e loginEvent
	err := db.QueryRow(`SELECT id,at,kind,ip,device FROM login_events WHERE kind IN ('login','recovery','limited') ORDER BY id DESC LIMIT 1`).Scan(&e.ID, &e.At, &e.Kind, &e.IP, &e.Device)
	if err != nil {
		return nil
	}
	return &e
}

func (a *Auth) activity(w http.ResponseWriter, r *http.Request) {
	cfg, err := loginSettings(a.st.db)
	if err != nil {
		authError(w)
		return
	}
	src := requestSource(r)
	created, seen := cfg.Policy.cutoffs()
	res, err := a.st.db.Exec(`UPDATE sessions SET last_seen=?,ip=? WHERE token_hash=? AND created>? AND last_seen>?`, time.Now().Unix(), src.IP, sessionKey(r), created, seen)
	if err != nil {
		authError(w)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		signedOut(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) devices(w http.ResponseWriter, r *http.Request) {
	cfg, err := loginSettings(a.st.db)
	if err != nil {
		authError(w)
		return
	}
	type device struct {
		ID       int64  `json:"id"`
		Created  int64  `json:"created"`
		LastSeen int64  `json:"last_seen"`
		IP       string `json:"ip"`
		Name     string `json:"device"`
		Secure   bool   `json:"secure"`
		Current  bool   `json:"current"`
	}
	created, seen := cfg.Policy.cutoffs()
	rows, err := a.st.db.Query(`SELECT id,created,last_seen,ip,device,secure,token_hash=? AS current FROM sessions WHERE created>? AND last_seen>? ORDER BY current DESC,last_seen DESC`, sessionKey(r), created, seen)
	if err != nil {
		authError(w)
		return
	}
	defer rows.Close()
	list := []device{}
	for rows.Next() {
		var d device
		if err := rows.Scan(&d.ID, &d.Created, &d.LastSeen, &d.IP, &d.Name, &d.Secure, &d.Current); err != nil {
			authError(w)
			return
		}
		list = append(list, d)
	}
	if rows.Err() != nil {
		authError(w)
		return
	}
	events, err := a.st.db.Query(`SELECT id,at,kind,ip,device FROM login_events ORDER BY id DESC LIMIT 100`)
	if err != nil {
		authError(w)
		return
	}
	defer events.Close()
	history := []loginEvent{}
	for events.Next() {
		var e loginEvent
		if err := events.Scan(&e.ID, &e.At, &e.Kind, &e.IP, &e.Device); err != nil {
			authError(w)
			return
		}
		history = append(history, e)
	}
	if events.Err() != nil {
		authError(w)
		return
	}
	writeJSON(w, map[string]any{"source": requestSource(r), "policy": cfg.Policy, "totp": len(cfg.TOTP) > 0, "remaining": len(cfg.Recovery), "sessions": list, "events": history})
}

func (a *Auth) revoke(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    int64  `json:"id"`
		Scope string `json:"scope"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	var condition string
	var args []any
	kind := "revoke"
	switch {
	case body.ID > 0 && body.Scope == "":
		condition = "id=? AND token_hash<>?"
		args = []any{body.ID, sessionKey(r)}
	case body.Scope == "others" && body.ID == 0:
		condition = "token_hash<>?"
		args = []any{sessionKey(r)}
		kind = "others"
	case body.Scope == "all" && body.ID == 0:
		condition = "1"
		kind = "all"
	default:
		writeError(w, 400, "BAD_REQUEST", "请选择要退出的设备")
		return
	}
	tx, err := a.st.db.Begin()
	if err != nil {
		authError(w)
		return
	}
	defer tx.Rollback()
	cfg, err := loginSettings(tx)
	if err != nil || !validSession(tx, cfg, requestSource(r), sessionKey(r)) {
		signedOut(w)
		return
	}
	if _, err = tx.Exec(`DELETE FROM sessions WHERE `+condition, args...); err != nil || recordEvent(tx, r, kind) != nil || tx.Commit() != nil {
		authError(w)
		return
	}
	if body.Scope == "all" {
		http.SetCookie(w, loginCookie(requestSource(r), "", -1))
	}
	a.recheck()
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	res, err := a.st.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, sessionKey(r))
	if err != nil {
		authError(w)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_ = recordEvent(a.st.db, r, "logout")
		a.recheck()
	}
	http.SetCookie(w, loginCookie(requestSource(r), "", -1))
	writeJSON(w, map[string]bool{"logged_in": false, "password_set": true})
}

type socketLogin struct {
	src    source
	key    string
	cancel context.CancelFunc
}

func (a *Auth) trackSocket(r *http.Request) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &socketLogin{requestSource(r), sessionKey(r), cancel}
	a.socketMu.Lock()
	a.sockets[c] = true
	a.socketMu.Unlock()
	cfg, err := loginSettings(a.st.db)
	if err != nil || !validSession(a.st.db, cfg, c.src, c.key) {
		cancel()
	}
	return ctx, func() {
		cancel()
		a.socketMu.Lock()
		delete(a.sockets, c)
		a.socketMu.Unlock()
	}
}

func (a *Auth) recheck() {
	a.socketMu.Lock()
	clients := make([]*socketLogin, 0, len(a.sockets))
	for c := range a.sockets {
		clients = append(clients, c)
	}
	a.socketMu.Unlock()
	if len(clients) == 0 {
		return
	}
	cfg, err := loginSettings(a.st.db)
	for _, c := range clients {
		if err != nil || !validSession(a.st.db, cfg, c.src, c.key) {
			c.cancel()
		}
	}
}

func (a *Auth) watchSessions(ctx context.Context) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			a.recheck()
		}
	}
}
