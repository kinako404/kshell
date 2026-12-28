package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// 服务器列表。密码只进不出：接口只说有没有存密码。

const (
	authPassword = "password"
	authKey      = "key"
)

type Host struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	FolderID    int64   `json:"folder_id"`
	Host        string  `json:"host"`
	Port        int     `json:"port"`
	User        string  `json:"user"`
	Auth        string  `json:"auth"`
	KeyID       int64   `json:"key_id"`
	JumpID      int64   `json:"jump_id"`   // 经过另一台服务器（SSH）
	ProxyID     int64   `json:"proxy_id"`  // 经过代理；和 JumpID 只能有一个
	Direct      bool    `json:"direct"`    // 始终直连；三个都没有 = 自动（傻瓜跳板）
	Agent       bool    `json:"agent"`     // 绑定了 agent
	AgentDir    string  `json:"agent_dir"` // 母目录下的文件夹名，第一次用时定下来
	Tags        tagList `json:"tags"`
	Note        string  `json:"note"`
	Created     int64   `json:"created"`
	LastUsed    int64   `json:"last_used"`
	HasPassword bool    `json:"has_password"`
	Connected   bool    `json:"connected"`
	Fingerprint string  `json:"fingerprint"`

	password string
}

const hostCols = `id, name, folder_id, host, port, user, auth, password, key_id, jump_id, proxy_id, direct, agent, agent_dir, tags, note, created, last_used`

func (s *Store) scanHost(sc interface{ Scan(...any) error }) (Host, error) {
	var h Host
	var enc []byte
	err := sc.Scan(&h.ID, &h.Name, &h.FolderID, &h.Host, &h.Port, &h.User, &h.Auth, &enc, &h.KeyID, &h.JumpID, &h.ProxyID, &h.Direct, &h.Agent, &h.AgentDir, &h.Tags, &h.Note, &h.Created, &h.LastUsed)
	if err != nil {
		return h, err
	}
	h.HasPassword = len(enc) > 0
	h.password, err = s.box.open("host.password", enc)
	return h, err
}

func (s *Store) Hosts() ([]Host, error) {
	rs, err := s.db.Query(`SELECT ` + hostCols + ` FROM hosts ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Host{}
	for rs.Next() {
		h, err := s.scanHost(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rs.Err()
}

func (s *Store) Host(id int64) (Host, error) {
	h, err := s.scanHost(s.db.QueryRow(`SELECT `+hostCols+` FROM hosts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return h, fmt.Errorf("没有编号为 %d 的服务器", id)
	}
	return h, err
}

func (s *Store) SaveHost(h *Host) error {
	enc, err := s.box.seal("host.password", h.password)
	if err != nil {
		return err
	}
	if h.ID == 0 {
		h.Created = time.Now().Unix()
		res, err := s.db.Exec(`INSERT INTO hosts (name, folder_id, host, port, user, auth, password, key_id, jump_id, proxy_id, direct, agent, agent_dir, tags, note, created)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, h.Name, h.FolderID, h.Host, h.Port, h.User, h.Auth, enc, h.KeyID, h.JumpID, h.ProxyID, h.Direct, h.Agent, h.AgentDir, h.Tags, h.Note, h.Created)
		if err != nil {
			return err
		}
		h.ID, err = res.LastInsertId()
		return err
	}
	_, err = s.db.Exec(`UPDATE hosts SET name=?, folder_id=?, host=?, port=?, user=?, auth=?, password=?, key_id=?, jump_id=?, proxy_id=?, direct=?, agent=?, agent_dir=?, tags=?, note=? WHERE id=?`,
		h.Name, h.FolderID, h.Host, h.Port, h.User, h.Auth, enc, h.KeyID, h.JumpID, h.ProxyID, h.Direct, h.Agent, h.AgentDir, h.Tags, h.Note, h.ID)
	return err
}

func (s *Store) hostKey(id int64) ([]byte, error) {
	var key []byte
	err := s.db.QueryRow(`SELECT key FROM host_keys WHERE host_id = ?`, id).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return key, err
}

func (s *Store) forgetHostKey(id int64) error {
	_, err := s.db.Exec(`DELETE FROM host_keys WHERE host_id = ?`, id)
	return err
}

func (s *Store) fingerprints() (map[int64]string, error) {
	rs, err := s.db.Query(`SELECT host_id, key FROM host_keys`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[int64]string{}
	for rs.Next() {
		var id int64
		var raw []byte
		if err := rs.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if k, err := ssh.ParsePublicKey(raw); err == nil {
			out[id] = ssh.FingerprintSHA256(k)
		}
	}
	return out, rs.Err()
}

func (s *Server) listHosts(w http.ResponseWriter, r *http.Request) {
	hosts, err := s.st.Hosts()
	if err != nil {
		s.fail(w, err)
		return
	}
	fps, err := s.st.fingerprints()
	if err != nil {
		s.fail(w, err)
		return
	}
	for i := range hosts {
		hosts[i].Connected = s.connected(hosts[i].ID)
		hosts[i].Fingerprint = fps[hosts[i].ID]
	}
	folders, err := s.st.Folders()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"hosts": hosts, "folders": folders})
}

// hostBody 是新建 / 修改 / 测试时浏览器发来的内容；password、tags 不带 = 保留原来的。
type hostBody struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	FolderID int64    `json:"folder_id"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	User     string   `json:"user"`
	Auth     string   `json:"auth"`
	Password *string  `json:"password"`
	KeyID    int64    `json:"key_id"`
	JumpID   int64    `json:"jump_id"`
	ProxyID  int64    `json:"proxy_id"`
	Direct   bool     `json:"direct"`
	Agent    bool     `json:"agent"`
	Tags     *tagList `json:"tags"`
	Note     string   `json:"note"`
}

// buildHost 检查 body 并套到 old（新建时是空的）上。
func (s *Server) buildHost(b hostBody, old Host) (Host, error) {
	h := old
	h.Host = strings.Trim(strings.TrimSpace(b.Host), "[]")
	h.Name = truncRunes(strings.TrimSpace(b.Name), 60)
	h.User = strings.TrimSpace(b.User)
	h.Note = truncRunes(strings.TrimSpace(b.Note), 500)
	if b.Tags != nil { // 还没刷新的网页不会带，保持原样
		h.Tags = b.Tags.clean()
	}
	h.Port, h.Auth, h.KeyID, h.JumpID, h.ProxyID, h.FolderID = b.Port, b.Auth, b.KeyID, b.JumpID, b.ProxyID, b.FolderID
	if h.Host == "" || strings.ContainsAny(h.Host, " \t\r\n/@") {
		return h, errors.New("地址要填 IP 或域名")
	}
	if h.Name == "" {
		h.Name = h.Host
	}
	if h.Port == 0 {
		h.Port = 22
	}
	if h.Port < 1 || h.Port > 65535 {
		return h, errors.New("端口要在 1 到 65535 之间")
	}
	if h.User == "" {
		h.User = "root"
	}
	switch h.Auth {
	case authPassword:
		h.KeyID = 0
		if b.Password != nil {
			h.password = *b.Password
		}
		if h.password == "" {
			return h, errors.New("还没填密码")
		}
	case authKey:
		h.password = ""
		if _, err := s.st.Key(h.KeyID); err != nil {
			return h, errors.New("选一把密钥（没有就先到“密钥”页添加）")
		}
	default:
		return h, errors.New("登录方式只能是密码或密钥")
	}
	if err := s.st.checkFolder(h.FolderID, 0); err != nil {
		return h, err
	}
	h.Direct = b.Direct && h.JumpID == 0 && h.ProxyID == 0
	h.Agent = b.Agent
	if h.ProxyID != 0 {
		if h.JumpID != 0 {
			return h, errors.New("SSH 跳板和代理只能选一个")
		}
		if _, err := s.st.Proxy(h.ProxyID); err != nil {
			return h, err
		}
	}
	return h, s.checkJump(h)
}

// checkJump 沿着跳板机往上走，绕回自己就拒绝。
func (s *Server) checkJump(h Host) error {
	if h.JumpID == 0 {
		return nil
	}
	hosts, err := s.st.Hosts()
	if err != nil {
		return err
	}
	jump := map[int64]int64{}
	for _, x := range hosts {
		jump[x.ID] = x.JumpID
	}
	seen := map[int64]bool{h.ID: h.ID != 0}
	for id := h.JumpID; id != 0; id = jump[id] {
		if _, ok := jump[id]; !ok {
			return errors.New("选的跳板机不存在")
		}
		if seen[id] {
			return errors.New("跳板机绕成了一圈")
		}
		seen[id] = true
	}
	return nil
}

func (s *Server) saveHost(w http.ResponseWriter, r *http.Request) {
	var body hostBody
	if !decodeBody(w, r, &body) {
		return
	}
	var old Host
	if r.PathValue("id") != "" {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		var err error
		if old, err = s.st.Host(id); err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
	}
	h, err := s.buildHost(body, old)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if h.Agent && !old.Agent {
		if _, err := findOmp(); err != nil {
			writeError(w, http.StatusBadRequest, "NO_AGENT", err.Error())
			return
		}
	}
	s.agentMu.Lock()
	err = s.st.SaveHost(&h)
	if err == nil && h.Agent {
		if _, err = s.prepareAgent(&h); err != nil {
			err = fmt.Errorf("服务器已保存，但准备 Agent 文件夹失败：%w", err)
		}
	}
	s.agentMu.Unlock()
	if err != nil {
		s.fail(w, err)
		return
	}
	if old.Agent && !h.Agent {
		s.agentStop(h.ID, "已关闭绑定 Agent")
	}
	if old.ID != 0 {
		moved := old.Host != h.Host || old.Port != h.Port || old.JumpID != h.JumpID || old.ProxyID != h.ProxyID
		if moved {
			if err := s.st.forgetHostKey(h.ID); err != nil {
				s.fail(w, err)
				return
			}
		}
		// 开着的终端留在旧连接上，之后新开的用新设置。
		s.retire(h.ID)
		if moved {
			s.sm.forget(h.ID)
		}
	}
	h.HasPassword = h.password != ""
	writeJSON(w, map[string]any{"host": h})
}

func (s *Server) deleteHost(w http.ResponseWriter, r *http.Request) {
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
		if h.JumpID == id {
			writeError(w, http.StatusConflict, "IN_USE", fmt.Sprintf("“%s”把它当跳板机，先改掉那边", h.Name))
			return
		}
	}
	if err := s.removeForwardsOf(hostNode(id)); err != nil {
		s.fail(w, err)
		return
	}
	for _, q := range []string{`DELETE FROM host_keys WHERE host_id = ?`, `DELETE FROM fav_dirs WHERE host_id = ?`, `DELETE FROM hosts WHERE id = ?`} {
		if _, err := s.st.db.Exec(q, id); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.termKillHost(id, "服务器已从列表删除")
	s.dropAll(id)
	log.Printf("删除服务器 %d", id)
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) forgetHostKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.st.forgetHostKey(id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// testHost 用表单里的设置真连一次，不保存任何东西。
func (s *Server) testHost(w http.ResponseWriter, r *http.Request) {
	var body hostBody
	if !decodeBody(w, r, &body) {
		return
	}
	var old Host
	if body.ID != 0 {
		var err error
		if old, err = s.st.Host(body.ID); err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
	}
	h, err := s.buildHost(body, old)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	var want []byte
	if old.ID != 0 && old.Host == h.Host && old.Port == h.Port && old.JumpID == h.JumpID && old.ProxyID == h.ProxyID {
		if want, err = s.st.hostKey(h.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	start := time.Now()
	fp := ""
	client, release, _, err := s.connect(ctx, h, want, func(k ssh.PublicKey) error {
		fp = ssh.FingerprintSHA256(k)
		return nil
	})
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "fingerprint": fp})
		return
	}
	defer release()
	defer client.Close()
	writeJSON(w, map[string]any{"ok": true, "fingerprint": fp, "ms": time.Since(start).Milliseconds(), "server": string(client.ServerVersion())})
}
