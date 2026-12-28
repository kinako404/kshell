package app

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pbkdf2Iter = 600000
	failWindow = 15 * time.Minute
	failPerIP  = 5
	failGlobal = 30
	csrfHeader = "X-Requested-With"
	csrfValue  = "kshell"
)

type Auth struct {
	st        *Store
	attemptMu sync.Mutex
	pending   enrollment
	fails     map[string][]time.Time
	global    []time.Time
	lockFails []time.Time
	onLock    func()
	socketMu  sync.Mutex
	sockets   map[*socketLogin]bool
}

func newAuth(st *Store) *Auth {
	return &Auth{st: st, fails: map[string][]time.Time{}, sockets: map[*socketLogin]bool{}}
}

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iter, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

func checkPassword(stored, pw string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[2])
	want, err2 := enc.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(want) != 32 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func (a *Auth) passwordHash() (string, error) {
	var h string
	_, err := a.st.Get("password_hash", &h)
	return h, err
}

func (a *Auth) SetPassword(pw string) error {
	h, err := hashPassword(pw)
	if err != nil {
		return err
	}
	tx, err := a.st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = setInTx(tx, "password_hash", h); err != nil {
		return err
	}
	return invalidate(tx, nil, "password")
}

func invalidate(tx *sql.Tx, r *http.Request, kind string) error {
	if _, err := tx.Exec(`DELETE FROM sessions`); err != nil {
		return err
	}
	if err := recordEvent(tx, r, kind); err != nil {
		return err
	}
	return tx.Commit()
}

func tokenHash(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func prune(ts []time.Time, now time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < failWindow {
			out = append(out, t)
		}
	}
	return out
}

func (a *Auth) limited(ip, action string) bool {
	now := time.Now()
	if action == "lock" {
		a.lockFails = prune(a.lockFails, now)
		return len(a.lockFails) >= failPerIP
	}
	for addr, ts := range a.fails {
		if ts = prune(ts, now); len(ts) == 0 {
			delete(a.fails, addr)
		} else {
			a.fails[addr] = ts
		}
	}
	a.global = prune(a.global, now)
	return len(a.fails[ip]) >= failPerIP || len(a.global) >= failGlobal
}

func (a *Auth) reject(w http.ResponseWriter, r *http.Request, action string) {
	ip := requestSource(r).IP
	now := time.Now()
	if action == "lock" {
		a.lockFails = append(a.lockFails, now)
	} else {
		a.fails[ip] = append(a.fails[ip], now)
		a.global = append(a.global, now)
	}
	kind := "failure"
	if a.limited(ip, action) {
		kind = "limited"
	}
	if recordEvent(a.st.db, r, kind) != nil {
		authError(w)
		return
	}
	writeError(w, 401, "BAD_CREDENTIALS", "密码或验证码不正确，已用过的验证码请等下一组")
}

func authError(w http.ResponseWriter) {
	writeError(w, 500, "INTERNAL", "无法处理登录信息，请检查服务状态")
}

func signedOut(w http.ResponseWriter) {
	writeError(w, 401, "UNAUTHORIZED", "需要重新登录")
}

type credentials struct {
	Password string `json:"password"`
	Current  string `json:"current"`
	New      string `json:"new"`
	Code     string `json:"code"`
	Action   string `json:"action"`
	Policy   policy `json:"policy"`
}

func (a *Auth) authenticate(w http.ResponseWriter, r *http.Request) {
	var body credentials
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&body); err != nil {
		writeError(w, 400, "BAD_REQUEST", "请求格式不对")
		return
	}
	switch r.URL.Path {
	case "/api/login":
		body.Action = "login"
		body.Current = body.Password
	case "/api/settings/password":
		body.Action = "password"
	case "/api/security":
		switch body.Action {
		case "setup", "enable", "disable", "configure", "lock":
		default:
			writeError(w, 400, "BAD_REQUEST", "未知操作")
			return
		}
	default:
		signedOut(w)
		return
	}
	a.attemptMu.Lock()
	defer a.attemptMu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	src := requestSource(r)
	if a.limited(src.IP, body.Action) {
		writeError(w, 429, "RATE_LIMITED", "验证失败次数太多，请 15 分钟后再试")
		return
	}
	stored, err := a.passwordHash()
	if err != nil {
		authError(w)
		return
	}
	if stored == "" {
		writeError(w, 403, "NO_PASSWORD", "还没有设置密码：在服务器上运行 ./kshell passwd")
		return
	}
	if !checkPassword(stored, body.Current) {
		a.reject(w, r, body.Action)
		return
	}
	var hash string
	if body.Action == "password" {
		if n := len([]rune(body.New)); n < 8 || n > 128 {
			writeError(w, 400, "WEAK_PASSWORD", "新密码要 8–128 个字符")
			return
		}
		if body.New == body.Current {
			writeError(w, 400, "SAME_PASSWORD", "新密码和当前密码一样")
			return
		}
		hash, err = hashPassword(body.New)
		if err != nil {
			authError(w)
			return
		}
	}
	// 验证密码时不占数据库连接；提交前复查本机命令行可能已改动的密码和策略。
	tx, err := a.st.db.BeginTx(r.Context(), nil)
	if err != nil {
		authError(w)
		return
	}
	defer tx.Rollback()
	cfg, err := loginSettings(tx)
	var current string
	if err != nil {
		authError(w)
		return
	}
	if _, err = getSetting(tx, "password_hash", &current); err != nil {
		authError(w)
		return
	}
	if current != stored || cfg.Locked || !cfg.Policy.permits(src) || body.Action != "login" && !validSession(tx, cfg, src, sessionKey(r)) {
		signedOut(w)
		return
	}
	if hash != "" && setInTx(tx, "password_hash", hash) != nil {
		authError(w)
		return
	}
	a.applySecurity(w, r, tx, cfg, body)
}

var publicAPI = map[string]bool{"/api/session": true, "/api/logout": true}

func (a *Auth) guardAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		web := strings.HasPrefix(path, "/api/")
		machine := path == "/mcp" || path == "/tunnel" || strings.HasPrefix(path, "/mcp/") || strings.HasPrefix(path, "/agentlink/")
		if !web && !machine || publicAPI[path] {
			next.ServeHTTP(w, r)
			return
		}
		cfg, err := loginSettings(a.st.db)
		if err != nil {
			authError(w)
			return
		}
		src := requestSource(r)
		addr, _ := netip.ParseAddr(src.IP)
		localAgent := !src.Proxy && addr.IsLoopback() && (strings.HasPrefix(path, "/agentlink/") || strings.HasPrefix(path, "/mcp/") && path != "/mcp/file")
		if cfg.Locked || src.IP == "" || machine && cfg.Policy.HTTPSOnly && !src.Secure && !localAgent || web && !cfg.Policy.permits(src) {
			if web && path != "/api/login" {
				signedOut(w)
			} else {
				writeError(w, 403, "FORBIDDEN", "服务已锁定或访问来源不符合安全策略")
			}
			return
		}
		if web && path != "/api/login" && !validSession(a.st.db, cfg, src, sessionKey(r)) {
			signedOut(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			write := r.Method != http.MethodGet && r.Method != http.MethodHead
			if write && r.Header.Get(csrfHeader) != csrfValue {
				writeError(w, 403, "FORBIDDEN", "请求缺少 "+csrfHeader+" 头")
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && (write || r.Header.Get("Upgrade") != "") {
				src, scheme, msg := requestSource(r), "http://", "请从同源页面访问"
				if src.Secure {
					scheme = "https://"
				}
				if !strings.EqualFold(origin, scheme+r.Host) {
					if !src.Proxy && src.IP != "" && r.Header.Get("X-Forwarded-Proto") != "" {
						msg = "反向代理 " + src.IP + " 不在信任名单里：启动参数加上 -trust-proxy " + src.IP + "（安装脚本用 KSHELL_TRUST_PROXY）"
					}
					writeError(w, 403, "FORBIDDEN", msg)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
