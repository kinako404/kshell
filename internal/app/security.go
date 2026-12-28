package app

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image/png"
	"net/http"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func (p *policy) validate(src source) error {
	if p.Hours < 1 || p.Hours > 168 || p.Idle < 0 || p.Idle > 1440 {
		return errors.New("有效期应为 1–168 小时，空闲时间应为 0–1440 分钟")
	}
	if p.HTTPSOnly && !src.Secure {
		return errors.New("请先通过 HTTPS 登录，再开启仅 HTTPS")
	}
	items := strings.Fields(strings.NewReplacer(",", " ", "，", " ").Replace(p.Allow))
	if len(items) > 128 || len(items) == 0 && strings.TrimSpace(p.Allow) != "" {
		return errors.New("白名单请填写 1–128 个 IP 或网段，留空表示不限制")
	}
	for i, item := range items {
		n, err := network(item)
		if err != nil || n.Addr().Is4In6() {
			return errors.New("请填写有效的 IP 或 CIDR 网段，每行一个")
		}
		if n.Bits() == n.Addr().BitLen() {
			items[i] = n.Addr().String()
		} else {
			items[i] = n.Masked().String()
		}
	}
	p.Allow = strings.Join(items, "\n")
	if !p.permits(src) {
		return errors.New("白名单必须包含当前访问 IP：" + src.IP)
	}
	return nil
}

type enrollment struct {
	key, secret string
	expires     time.Time
}

func (a *Auth) setupTOTP(w http.ResponseWriter, r *http.Request) {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "kshell", AccountName: r.Host})
	if err != nil {
		authError(w)
		return
	}
	img, err := key.Image(240, 240)
	var b bytes.Buffer
	if err != nil || png.Encode(&b, img) != nil {
		authError(w)
		return
	}
	a.pending = enrollment{sessionKey(r), key.Secret(), time.Now().Add(5 * time.Minute)}
	writeJSON(w, map[string]string{"secret": key.Secret(), "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())})
}

func (cfg *loginConfig) acceptCode(secret, code string) bool {
	now := time.Now().Unix() / 30
	for _, step := range []int64{now, now - 1, now + 1} {
		if step <= cfg.Step {
			continue
		}
		ok, err := totp.ValidateCustom(code, secret, time.Unix(step*30, 0), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err == nil && ok {
			cfg.Step = step
			return true
		}
	}
	return false
}

func (cfg *loginConfig) useRecovery(code string) bool {
	digest := tokenHash(strings.ToLower(code))
	for i, h := range cfg.Recovery {
		if subtle.ConstantTimeCompare([]byte(h), []byte(digest)) == 1 {
			cfg.Recovery = append(cfg.Recovery[:i], cfg.Recovery[i+1:]...)
			return true
		}
	}
	return false
}

func (cfg *loginConfig) recoveryCodes() []string {
	codes := make([]string, 8)
	cfg.Recovery = make([]string, len(codes))
	for i := range codes {
		var raw [12]byte
		rand.Read(raw[:])
		codes[i] = hex.EncodeToString(raw[:])
		cfg.Recovery[i] = tokenHash(codes[i])
	}
	return codes
}

func (cfg *loginConfig) disableTOTP() {
	cfg.TOTP, cfg.Recovery, cfg.Step = nil, nil, 0
}

// 时间步、恢复码、配置和新会话一起提交。出错时不消耗用户的验证码。
func (a *Auth) applySecurity(w http.ResponseWriter, r *http.Request, tx *sql.Tx, cfg loginConfig, body credentials) {
	src := requestSource(r)
	enabled := len(cfg.TOTP) != 0
	code := strings.TrimSpace(body.Code)
	out := map[string]any{"logged_in": true, "password_set": true, "secure": src.Secure}
	usedRecovery := false
	if enabled {
		secret, err := a.st.box.open("login.totp", cfg.TOTP)
		if err != nil {
			authError(w)
			return
		}
		if !cfg.acceptCode(secret, code) {
			if !cfg.useRecovery(code) {
				tx.Rollback()
				a.reject(w, r, body.Action)
				return
			}
			if recordEvent(tx, r, "recovery") != nil {
				authError(w)
				return
			}
			usedRecovery = true
		}
	}
	switch body.Action {
	case "setup", "enable":
		if enabled {
			writeError(w, 409, "ALREADY_ENABLED", "已开启双因素认证")
			return
		}
		if body.Action == "setup" {
			tx.Rollback()
			a.setupTOTP(w, r)
			return
		}
		p := a.pending
		if p.key != sessionKey(r) || !time.Now().Before(p.expires) {
			writeError(w, 400, "EXPIRED", "绑定请求已过期，请重新扫码")
			return
		}
		if !cfg.acceptCode(p.secret, code) {
			tx.Rollback()
			a.reject(w, r, body.Action)
			return
		}
		var err error
		cfg.TOTP, err = a.st.box.seal("login.totp", p.secret)
		if err != nil {
			authError(w)
			return
		}
		out["codes"] = cfg.recoveryCodes()
	case "disable":
		if !enabled {
			writeError(w, 409, "DISABLED", "双因素认证已关闭")
			return
		}
		cfg.disableTOTP()
	case "configure":
		if err := body.Policy.validate(src); err != nil {
			writeError(w, 400, "BAD_POLICY", err.Error())
			return
		}
		cfg.Policy = body.Policy
	case "lock":
		cfg.Locked = true
	}
	if enabled || body.Action != "login" {
		if setInTx(tx, "login_security", cfg) != nil {
			authError(w)
			return
		}
	}
	if body.Action != "login" {
		if _, err := tx.Exec(`DELETE FROM sessions`); err != nil {
			authError(w)
			return
		}
	}
	cookie := loginCookie(src, "", -1)
	if !cfg.Locked {
		var err error
		cookie, err = issueSession(tx, r, cfg.Policy)
		if err != nil {
			authError(w)
			return
		}
	}
	if (body.Action != "login" || !usedRecovery) && recordEvent(tx, r, body.Action) != nil {
		authError(w)
		return
	}
	if body.Action == "login" {
		out["notice"] = latestNotice(tx)
	}
	if tx.Commit() != nil {
		authError(w)
		return
	}
	if body.Action != "login" {
		a.pending = enrollment{}
	}
	http.SetCookie(w, cookie)
	a.recheck()
	if cfg.Locked && a.onLock != nil {
		a.onLock()
	}
	out["totp"], out["logged_in"], out["locked"] = len(cfg.TOTP) > 0, !cfg.Locked, cfg.Locked
	writeJSON(w, out)
}

func (a *Auth) recoverAccess(action string) error {
	tx, err := a.st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cfg, err := loginSettings(tx)
	if err != nil {
		return err
	}
	switch action {
	case "unlock":
		cfg.Locked = false
	case "reset-2fa":
		cfg.disableTOTP()
	case "reset-access":
		cfg.Policy.Allow, cfg.Policy.HTTPSOnly = "", false
	default:
		return errors.New("未知的恢复操作")
	}
	if err = setInTx(tx, "login_security", cfg); err != nil {
		return err
	}
	return invalidate(tx, nil, action)
}
