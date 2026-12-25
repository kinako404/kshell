package app

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MCP 口令：用户在连接管理器里给一台服务器、一个文件夹或者全部服务器生成，贴进和 agent 的对话，
// agent 用它说明自己能动哪些。要和 MCP 令牌一起用，单独一串没有用。库里只存哈希，所以只在
// 生成时看得到。文件夹的口令按当时里面有什么算，移进移出都跟着变。

const mcpCodePrefix = "MCPssh-"

const mcpCodesSchema = `
CREATE TABLE IF NOT EXISTS mcp_codes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	hash TEXT NOT NULL UNIQUE, host_id INTEGER NOT NULL DEFAULT 0, folder_id INTEGER NOT NULL DEFAULT 0,
	created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0, last_used INTEGER NOT NULL DEFAULT 0
);
`

type mcpCode struct {
	ID       int64 `json:"id"`
	HostID   int64 `json:"host_id"`
	FolderID int64 `json:"folder_id"` // 两个都是 0 = 全部服务器
	Created  int64 `json:"created"`
	Expires  int64 `json:"expires"` // 0 = 不过期
	LastUsed int64 `json:"last_used"`
}

const mcpCodeCols = `id, host_id, folder_id, created, expires, last_used`

func scanMCPCode(sc interface{ Scan(...any) error }) (c mcpCode, err error) {
	err = sc.Scan(&c.ID, &c.HostID, &c.FolderID, &c.Created, &c.Expires, &c.LastUsed)
	return c, err
}

func mcpCodeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// mcpCodes 列出还有效的口令，顺便清掉过期的和对象已经删掉的。
func (s *Store) mcpCodes() ([]mcpCode, error) {
	if _, err := s.db.Exec(`DELETE FROM mcp_codes WHERE (expires > 0 AND expires <= ?)
		OR (host_id > 0 AND host_id NOT IN (SELECT id FROM hosts)) OR (folder_id > 0 AND folder_id NOT IN (SELECT id FROM folders))`, time.Now().Unix()); err != nil {
		return nil, err
	}
	rs, err := s.db.Query(`SELECT ` + mcpCodeCols + ` FROM mcp_codes ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []mcpCode{}
	for rs.Next() {
		c, err := scanMCPCode(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rs.Err()
}

var errNoCode = errors.New("口令不对、过期了或者被作废了，请用户在 kshell 的连接管理器里右键服务器，重新复制一个 MCP 口令")

// mcpScope 返回满足条件的口令现在能动的服务器。
func (s *Store) mcpScope(where string, arg any) (mcpCode, []Host, error) {
	c, err := scanMCPCode(s.db.QueryRow(`SELECT `+mcpCodeCols+` FROM mcp_codes WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) || err == nil && c.Expires > 0 && c.Expires <= time.Now().Unix() {
		return c, nil, errNoCode
	}
	if err != nil {
		return c, nil, err
	}
	hosts, err := s.Hosts()
	if err != nil {
		return c, nil, err
	}
	folders, err := s.Folders()
	if err != nil {
		return c, nil, err
	}
	parent := map[int64]int64{}
	for _, f := range folders {
		parent[f.ID] = f.ParentID
	}
	inside := func(id int64) bool {
		for n := 0; id != 0 && n <= len(folders); n++ {
			if id == c.FolderID {
				return true
			}
			id = parent[id]
		}
		return false
	}
	return c, slices.DeleteFunc(hosts, func(h Host) bool {
		switch {
		case c.HostID != 0:
			return h.ID != c.HostID
		case c.FolderID != 0:
			return !inside(h.FolderID)
		}
		return false
	}), nil
}

func (s *Server) mcpCodesGet(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.mcpCodes()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"codes": list})
}

func (s *Server) mcpCodeAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HostID   int64 `json:"host_id"`
		FolderID int64 `json:"folder_id"`
		Hours    int64 `json:"hours"` // 0 = 不过期
	}
	if !decodeBody(w, r, &body) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", msg) }
	if body.Hours < 0 || body.Hours > 24*366 || body.HostID != 0 && body.FolderID != 0 {
		bad("参数不对")
		return
	}
	if body.HostID != 0 {
		if _, err := s.st.Host(body.HostID); err != nil {
			bad(err.Error())
			return
		}
	}
	if err := s.st.checkFolder(body.FolderID, 0); err != nil {
		bad(err.Error())
		return
	}
	m, err := s.mcpSettings()
	if err != nil {
		s.fail(w, err)
		return
	}
	if !m.Enabled {
		writeError(w, http.StatusConflict, "MCP_OFF", "先在设置 → MCP 里打开，再来生成口令")
		return
	}
	raw := make([]byte, 15)
	if _, err := rand.Read(raw); err != nil {
		s.fail(w, err)
		return
	}
	code := mcpCodePrefix + strings.ToLower(base32.StdEncoding.EncodeToString(raw))
	now, expires := time.Now().Unix(), int64(0)
	if body.Hours > 0 {
		expires = now + body.Hours*3600
	}
	if _, err := s.st.db.Exec(`INSERT INTO mcp_codes (hash, host_id, folder_id, created, expires) VALUES (?,?,?,?,?)`,
		mcpCodeHash(code), body.HostID, body.FolderID, now, expires); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"code": code, "expires": expires})
}

func (s *Server) mcpCodeDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.st.db.Exec(`DELETE FROM mcp_codes WHERE id = ?`, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

var (
	ipInName  = regexp.MustCompile(`\d{1,3}(\.\d{1,3}){3}|[0-9a-fA-F]*:[0-9a-fA-F:]*:[0-9a-fA-F]*`)
	ipInError = regexp.MustCompile(`\d{1,3}(\.\d{1,3}){3}(:\d+)?|\[[0-9a-fA-F:.]+(%\w+)?\](:\d+)?`)
)

// mcpName 是给 agent 看的名称：没起名的服务器名称就是地址，换成编号。
func mcpName(h Host) string {
	if strings.EqualFold(h.Name, h.Host) || ipInName.MatchString(h.Name) {
		return "服务器 " + strconv.FormatInt(h.ID, 10)
	}
	return h.Name
}

// hideAddr 去掉报错里的地址，跳板和代理的也一样。
func (s *Server) hideAddr(err error) error {
	if err == nil {
		return nil
	}
	var addrs []string
	hosts, err1 := s.st.Hosts()
	proxies, err2 := s.st.Proxies()
	if err1 != nil || err2 != nil {
		return errors.New("出错了，详细原因请用户在 kshell 里看")
	}
	for _, h := range hosts {
		addrs = append(addrs, h.Host)
	}
	for _, p := range proxies {
		addrs = append(addrs, p.Host)
	}
	slices.SortFunc(addrs, func(a, b string) int { return len(b) - len(a) })
	msg := err.Error()
	for _, a := range slices.Compact(addrs) {
		msg = regexp.MustCompile(`(?i)\[?`+regexp.QuoteMeta(a)+`\]?(:\d+)?`).ReplaceAllLiteralString(msg, "***")
	}
	return errors.New(ipInError.ReplaceAllLiteralString(msg, "***"))
}
