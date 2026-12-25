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
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 给 kshell 以外的 agent（别的机器上的 Kimi Code、Claude Code……）用的 MCP 接口：POST /mcp。
// 在设置里打开后，凭一个令牌能操作所有服务器，每个工具用 server 参数说明是哪一台。
// 服务器的密码、密钥不会给出去。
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

const mcpOpenDoc = `kshell 管着用户的一批服务器，这里的工具可以直接操作它们，不需要密码和 SSH 密钥。
先用 list_servers 看有哪些，再把名称或编号填进其它工具的 server 参数。这些命令都在远程服务器上执行，不在你自己这台机器上。
会丢数据、断网、重启服务器的操作，先问用户。`

func withServer(t mcpTool) mcpTool {
	props := maps.Clone(t.InputSchema["properties"].(map[string]any))
	props["server"] = mcpProp("string", "哪台服务器：list_servers 里的名称或编号")
	t.InputSchema = mcpArgs(append([]string{"server"}, t.InputSchema["required"].([]string)...), props)
	return t
}

var mcpOpenTools = func() []mcpTool {
	out := []mcpTool{{
		Name:        "list_servers",
		Description: "列出用户的所有服务器：编号、名称、登录地址、所在文件夹、备注，以及用户现在有没有开着它的终端。",
		InputSchema: mcpArgs([]string{}, map[string]any{}),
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
		if t.Name == "list_servers" {
			return s.mcpServers()
		}
		var a struct {
			Server any    `json:"server"`
			Remote string `json:"remote"`
		}
		if err := json.Unmarshal(args, &a); err != nil || a.Server == nil {
			return "", errors.New("server 要填服务器的名称或编号，用 list_servers 查")
		}
		h, err := s.findServer(strings.TrimSpace(fmt.Sprint(a.Server)))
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
		return s.mcpFileLink(r, m, t.Name, h.ID, remote), nil
	})
}

func (s *Server) mcpServers() (string, error) {
	hosts, err := s.st.Hosts()
	if err != nil {
		return "", err
	}
	folders, err := s.st.Folders()
	if err != nil {
		return "", err
	}
	byID := map[int64]Folder{}
	for _, f := range folders {
		byID[f.ID] = f
	}
	type server struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Address  string `json:"address"`
		Folder   string `json:"folder,omitempty"`
		Note     string `json:"note,omitempty"`
		Terminal bool   `json:"terminal_open"`
	}
	var out strings.Builder
	for _, h := range hosts {
		var in []string
		for f, ok := byID[h.FolderID]; ok && len(in) < len(folders); f, ok = byID[f.ParentID] {
			in = append(in, f.Name)
		}
		slices.Reverse(in)
		_, err := s.userTerm(h.ID)
		b, err := json.Marshal(server{h.ID, h.Name, h.User + "@" + net.JoinHostPort(h.Host, strconv.Itoa(h.Port)), strings.Join(in, "/"), h.Note, err == nil})
		if err != nil {
			return "", err
		}
		out.Write(append(b, '\n'))
	}
	if out.Len() == 0 {
		return "还没有服务器，请用户先在 kshell 里添加", nil
	}
	return out.String(), nil
}

// findServer 按名称、编号、地址的顺序找；一样的有好几台时让 agent 用编号说清楚。
func (s *Server) findServer(q string) (Host, error) {
	hosts, err := s.st.Hosts()
	if err != nil {
		return Host{}, err
	}
	for _, match := range []func(h Host) bool{
		func(h Host) bool { return strings.EqualFold(h.Name, q) },
		func(h Host) bool { return strconv.FormatInt(h.ID, 10) == q },
		func(h Host) bool { return strings.EqualFold(h.Host, q) },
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
			return Host{}, fmt.Errorf("有 %d 台都对得上“%s”，改用编号：%s", len(found), q, strings.Join(ids, "、"))
		}
	}
	return Host{}, fmt.Errorf("没有叫“%s”的服务器，用 list_servers 查", q)
}

func (s *Server) mcpFileSig(m mcpSettings, op, host, exp, remote string) string {
	return s.st.box.token(strings.Join([]string{"mcpfile", m.Nonce, op, host, exp, remote}, ":"))
}

func (s *Server) mcpFileLink(r *http.Request, m mcpSettings, op string, hostID int64, remote string) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	host, exp := strconv.FormatInt(hostID, 10), strconv.FormatInt(time.Now().Add(mcpLinkKeep).Unix(), 10)
	q := url.Values{"server": {host}, "path": {remote}, "exp": {exp}, "sig": {s.mcpFileSig(m, op, host, exp, remote)}}
	link := shellQuote((&url.URL{Scheme: scheme, Host: r.Host, Path: "/mcp/file", RawQuery: q.Encode()}).String())
	if op == "upload" {
		return "在你自己的机器上执行，把“本地文件”换成要传的文件：\ncurl -sS --fail-with-body -T 本地文件 " + link
	}
	return "在你自己的机器上执行：\ncurl -fsS -o " + shellQuote(path.Base(remote)) + " " + link
}

// mcpFileAuth 核对链接，返回服务器编号和文件路径。
func (s *Server) mcpFileAuth(w http.ResponseWriter, r *http.Request, op string) (int64, string, bool) {
	m, err := s.mcpSettings()
	if err != nil {
		s.fail(w, err)
		return 0, "", false
	}
	q := r.URL.Query()
	host, exp, remote := q.Get("server"), q.Get("exp"), q.Get("path")
	want := s.mcpFileSig(m, op, host, exp, remote)
	until, _ := strconv.ParseInt(exp, 10, 64)
	id, _ := strconv.ParseInt(host, 10, 64)
	if !m.Enabled || subtle.ConstantTimeCompare([]byte(q.Get("sig")), []byte(want)) != 1 || time.Now().Unix() > until {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "链接不对或者过期了，重新要一个")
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
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
		return
	}
	defer release()
	text, err := s.putFile(c, id, remote, r.Body, 0o644)
	if err != nil {
		writeError(w, http.StatusBadGateway, "FILE", err.Error())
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
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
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
