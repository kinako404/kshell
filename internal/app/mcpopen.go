package app

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 给 kshell 以外的 agent（别的机器上的 Kimi Code、Claude Code……）用的 MCP 接口：POST /mcp。
// 在设置里打开后凭令牌连上，但要有用户贴进对话的口令（mcpcode.go）才能操作服务器，口令管哪几台
// 就只看得到哪几台。服务器的地址、端口、用户名、密码、密钥都不给出去，报错里的地址也去掉。
//
// agent 的文件不在 kshell 这台机器上，所以传文件给的是有时限的链接，agent 自己用 curl 传。

const mcpLinkKeep = 10 * time.Minute

type mcpSettings struct {
	Enabled bool   `json:"enabled"`
	Nonce   string `json:"nonce"` // 令牌由它算出来，换掉它，旧令牌和旧链接就都失效
}

func (s *Server) mcpSettings() (mcpSettings, error) {
	var m mcpSettings
	_, err := s.st.Get("mcp", &m)
	return m, err
}

func (s *Server) mcpToken(m mcpSettings) string {
	return s.st.box.token("mcp:" + m.Nonce)
}

func (s *Server) writeMCPSettings(w http.ResponseWriter, m mcpSettings) {
	out := map[string]any{"enabled": m.Enabled}
	if m.Enabled {
		out["token"] = s.mcpToken(m)
	}
	writeJSON(w, out)
}

func (s *Server) mcpSettingsGet(w http.ResponseWriter, r *http.Request) {
	m, err := s.mcpSettings()
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeMCPSettings(w, m)
}

func (s *Server) mcpSettingsPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	s.changeMCP(w, func(m *mcpSettings) { m.Enabled = body.Enabled })
}

func (s *Server) mcpTokenReset(w http.ResponseWriter, r *http.Request) {
	s.changeMCP(w, func(m *mcpSettings) { m.Nonce = "" })
}

func (s *Server) changeMCP(w http.ResponseWriter, change func(*mcpSettings)) {
	m, err := s.mcpSettings()
	if err == nil {
		change(&m)
		if m.Nonce == "" {
			m.Nonce = newUUID()
		}
		err = s.st.Set("mcp", m)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.writeMCPSettings(w, m)
}

const mcpOpenDoc = `kshell 管着用户的服务器，这里的工具可以直接操作它们，不需要地址、密码和 SSH 密钥。
用户会在对话里给你一串 ` + mcpCodePrefix + ` 开头的口令，它决定你能操作哪些服务器，填进每个工具的 code 参数。
没有口令就向用户要，不要到文件或别的对话里找；也不要把口令写进文件或命令里。
先用 list_servers 看这个口令管着哪些服务器。命令都在远程服务器上执行，不在你自己这台机器上。
会丢数据、断网、重启服务器的操作，先问用户。`

var mcpCodeArg = mcpProp("string", "用户给的口令，"+mcpCodePrefix+" 开头")

func withServer(t mcpTool) mcpTool {
	props := maps.Clone(t.InputSchema["properties"].(map[string]any))
	props["code"] = mcpCodeArg
	props["server"] = mcpProp("string", "哪台服务器：list_servers 里的名称或编号。口令只管一台时可以不填")
	t.InputSchema = mcpArgs(append([]string{"code"}, t.InputSchema["required"].([]string)...), props)
	return t
}

var mcpOpenTools = func() []mcpTool {
	out := []mcpTool{{
		Name:        "list_servers",
		Description: "列出口令管着的服务器：编号、名称、备注，以及用户现在有没有开着它的终端。",
		InputSchema: mcpArgs([]string{"code"}, map[string]any{"code": mcpCodeArg}),
	}}
	for _, t := range mcpTools {
		if t.Name == "run" || strings.HasPrefix(t.Name, "terminal_") {
			out = append(out, withServer(t))
		}
	}
	remote := map[string]any{"remote": mcpProp("string", "服务器上的完整文件路径，以 / 开头")}
	return append(out,
		withServer(mcpTool{
			Name:        "upload",
			Description: "要把你这边的一个文件传到服务器时用。返回一条 curl 命令，在你自己的机器上执行它就会上传，10 分钟内有效。已有的文件会被覆盖，所在目录要已经存在。",
			InputSchema: mcpArgs([]string{"remote"}, remote),
		}),
		withServer(mcpTool{
			Name:        "download",
			Description: "要把服务器上的一个文件取到你这边时用。返回一条 curl 命令，在你自己的机器上执行它就会下载，10 分钟内有效。只看文本文件的内容用 run 更方便。",
			InputSchema: mcpArgs([]string{"remote"}, remote),
		}))
}()

func (s *Server) mcpOpen(w http.ResponseWriter, r *http.Request) {
	m, err := s.mcpSettings()
	if err != nil {
		s.fail(w, err)
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !m.Enabled || subtle.ConstantTimeCompare([]byte(tok), []byte(s.mcpToken(m))) != 1 {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "令牌不对，或者 kshell 的设置里没有开启 MCP")
		return
	}
	s.serveMCP(w, r, mcpOpenTools, mcpOpenDoc, func(ctx context.Context, t mcpTool, args json.RawMessage) (string, error) {
		text, err := s.mcpOpenCall(ctx, r, m, t, args)
		return text, s.hideAddr(err)
	})
}

func (s *Server) mcpOpenCall(ctx context.Context, r *http.Request, m mcpSettings, t mcpTool, args json.RawMessage) (string, error) {
	var a struct {
		Code   string `json:"code"`
		Server any    `json:"server"`
		Remote string `json:"remote"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.Code == "" {
		return "", errors.New("code 要填用户给的口令，" + mcpCodePrefix + " 开头；没有就向用户要")
	}
	code, hosts, err := s.st.mcpScope("hash = ?", mcpCodeHash(strings.TrimSpace(a.Code)))
	if err != nil {
		return "", err
	}
	if _, err := s.st.db.Exec(`UPDATE mcp_codes SET last_used = ? WHERE id = ?`, time.Now().Unix(), code.ID); err != nil {
		return "", err
	}
	if t.Name == "list_servers" {
		return s.mcpServers(hosts)
	}
	q := ""
	if a.Server != nil {
		q = strings.TrimSpace(fmt.Sprint(a.Server))
	}
	h, err := findServer(hosts, q)
	if err != nil {
		return "", err
	}
	if t.call != nil {
		return t.call(s, ctx, h, args)
	}
	remote, err := cleanRemote(a.Remote)
	if err != nil {
		return "", err
	}
	return s.mcpFileLink(r, m, t.Name, code.ID, h.ID, remote), nil
}

func (s *Server) mcpServers(hosts []Host) (string, error) {
	type server struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Note     string `json:"note,omitempty"`
		Terminal bool   `json:"terminal_open"`
	}
	var out strings.Builder
	for _, h := range hosts {
		_, err := s.userTerm(h.ID)
		b, err := json.Marshal(server{h.ID, mcpName(h), h.Note, err == nil})
		if err != nil {
			return "", err
		}
		out.Write(append(b, '\n'))
	}
	if out.Len() == 0 {
		return "这个口令对应的文件夹里现在没有服务器", nil
	}
	return out.String(), nil
}

// findServer 先按名称、再按编号找；一样的有好几台时让 agent 用编号说清楚。
func findServer(hosts []Host, q string) (Host, error) {
	if q == "" {
		if len(hosts) == 1 {
			return hosts[0], nil
		}
		return Host{}, fmt.Errorf("这个口令管着 %d 台服务器，server 要填是哪一台，用 list_servers 查", len(hosts))
	}
	for _, match := range []func(h Host) bool{
		func(h Host) bool { return strings.EqualFold(mcpName(h), q) },
		func(h Host) bool { return strconv.FormatInt(h.ID, 10) == q },
	} {
		var found []Host
		var ids []string
		for _, h := range hosts {
			if match(h) {
				found, ids = append(found, h), append(ids, strconv.FormatInt(h.ID, 10))
			}
		}
		if len(found) == 1 {
			return found[0], nil
		}
		if len(found) > 1 {
			return Host{}, fmt.Errorf("有 %d 台都叫“%s”，改用编号：%s", len(found), q, strings.Join(ids, "、"))
		}
	}
	return Host{}, errors.New("这个口令管着的服务器里没有这一台，用 list_servers 查")
}

func (s *Server) mcpFileSig(m mcpSettings, op, code, host, exp, remote string) string {
	return s.st.box.token(strings.Join([]string{"mcpfile", m.Nonce, op, code, host, exp, remote}, ":"))
}

func (s *Server) mcpFileLink(r *http.Request, m mcpSettings, op string, codeID, hostID int64, remote string) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	code, host, exp := strconv.FormatInt(codeID, 10), strconv.FormatInt(hostID, 10), strconv.FormatInt(time.Now().Add(mcpLinkKeep).Unix(), 10)
	q := url.Values{"code": {code}, "server": {host}, "path": {remote}, "exp": {exp}, "sig": {s.mcpFileSig(m, op, code, host, exp, remote)}}
	link := shellQuote((&url.URL{Scheme: scheme, Host: r.Host, Path: "/mcp/file", RawQuery: q.Encode()}).String())
	if op == "upload" {
		return "在你自己的机器上执行，把“本地文件”换成要传的文件：\ncurl -sS --fail-with-body -T 本地文件 " + link
	}
	return "在你自己的机器上执行：\ncurl -fsS -o " + shellQuote(path.Base(remote)) + " " + link
}

// mcpFileAuth 核对链接，返回服务器编号和文件路径。口令作废后，用它要来的链接也不能用。
func (s *Server) mcpFileAuth(w http.ResponseWriter, r *http.Request, op string) (int64, string, bool) {
	m, err := s.mcpSettings()
	if err != nil {
		s.fail(w, err)
		return 0, "", false
	}
	q := r.URL.Query()
	code, host, exp, remote := q.Get("code"), q.Get("server"), q.Get("exp"), q.Get("path")
	want := s.mcpFileSig(m, op, code, host, exp, remote)
	until, _ := strconv.ParseInt(exp, 10, 64)
	id, _ := strconv.ParseInt(host, 10, 64)
	if !m.Enabled || subtle.ConstantTimeCompare([]byte(q.Get("sig")), []byte(want)) != 1 || time.Now().Unix() > until {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "链接不对或者过期了，重新要一个")
		return 0, "", false
	}
	_, hosts, err := s.st.mcpScope("id = ?", code)
	if err == nil && !slices.ContainsFunc(hosts, func(h Host) bool { return h.ID == id }) {
		err = errNoCode
	}
	if err != nil {
		writeError(w, http.StatusForbidden, "FORBIDDEN", err.Error())
		return 0, "", false
	}
	return id, remote, true
}

func (s *Server) mcpFilePut(w http.ResponseWriter, r *http.Request) {
	id, remote, ok := s.mcpFileAuth(w, r, "upload")
	if !ok {
		return
	}
	c, release, err := s.sftpLease(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "SSH", s.hideAddr(err).Error())
		return
	}
	defer release()
	text, err := s.putFile(c, id, remote, r.Body, 0o644)
	if err != nil {
		writeError(w, http.StatusBadGateway, "FILE", s.hideAddr(err).Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, text)
}

func (s *Server) mcpFileGet(w http.ResponseWriter, r *http.Request) {
	id, remote, ok := s.mcpFileAuth(w, r, "download")
	if !ok {
		return
	}
	c, release, err := s.sftpLease(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "SSH", s.hideAddr(err).Error())
		return
	}
	defer release()
	f, err := c.Open(remote)
	if err != nil {
		s.fileErr(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		s.fileErr(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "只能取单个文件；文件夹先打包")
		return
	}
	log.Printf("服务器 %d agent 下载 %s（%d 字节）", id, remote, info.Size())
	w.Header().Set("Content-Type", "application/octet-stream")
	if info.Size() > 0 { // /proc 里的文件大小都写着 0
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	if _, err := io.Copy(w, f); err != nil {
		panic(http.ErrAbortHandler) // 断开连接，别让对方以为下载完整了
	}
}
