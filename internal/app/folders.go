package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

// 连接管理器里的文件夹，可以一层套一层；parent_id 0 是最外层。允许重名。

type Folder struct {
	ID       int64  `json:"id"`
	ParentID int64  `json:"parent_id"`
	Name     string `json:"name"`
}

const foldersSchema = `
CREATE TABLE IF NOT EXISTS folders (id INTEGER PRIMARY KEY AUTOINCREMENT, parent_id INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL);
`

// migrateGroups 把旧库里单层的分组（hosts.grp）换成文件夹。
func migrateGroups(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('hosts') WHERE name = 'grp'`).Scan(&n); err != nil || n == 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE hosts ADD COLUMN folder_id INTEGER NOT NULL DEFAULT 0`,
		`INSERT INTO folders (parent_id, name) SELECT DISTINCT 0, grp FROM hosts WHERE grp <> ''`,
		`UPDATE hosts SET folder_id = COALESCE((SELECT id FROM folders WHERE parent_id = 0 AND name = hosts.grp), 0)`,
		`ALTER TABLE hosts DROP COLUMN grp`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Folders() ([]Folder, error) {
	rs, err := s.db.Query(`SELECT id, parent_id, name FROM folders ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Folder{}
	for rs.Next() {
		var f Folder
		if err := rs.Scan(&f.ID, &f.ParentID, &f.Name); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rs.Err()
}

// checkFolder 检查文件夹 id 存在（0 是最外层）；self 非 0 时还要求 id 不在 self 里面。
func (s *Store) checkFolder(id, self int64) error {
	list, err := s.Folders()
	if err != nil {
		return err
	}
	parent := map[int64]int64{}
	for _, f := range list {
		parent[f.ID] = f.ParentID
	}
	for ; id != 0; id = parent[id] {
		if _, ok := parent[id]; !ok {
			return errors.New("文件夹不存在")
		}
		if id == self {
			return errors.New("不能把文件夹移到它自己里面")
		}
	}
	return nil
}

// saveFolder 新建文件夹，或者（带 id）改名和移动。
func (s *Server) saveFolder(w http.ResponseWriter, r *http.Request) {
	var f Folder
	if !decodeBody(w, r, &f) {
		return
	}
	f.ID = 0
	if r.PathValue("id") != "" {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		if err := s.st.checkFolder(id, 0); err != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
		f.ID = id
	}
	f.Name = truncRunes(strings.TrimSpace(f.Name), 60)
	if f.Name == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "文件夹名不能为空")
		return
	}
	if err := s.st.checkFolder(f.ParentID, f.ID); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	var err error
	if f.ID != 0 {
		_, err = s.st.db.Exec(`UPDATE folders SET parent_id = ?, name = ? WHERE id = ?`, f.ParentID, f.Name, f.ID)
	} else {
		var res sql.Result
		if res, err = s.st.db.Exec(`INSERT INTO folders (parent_id, name) VALUES (?, ?)`, f.ParentID, f.Name); err == nil {
			f.ID, err = res.LastInsertId()
		}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"folder": f})
}

// deleteFolder 只删文件夹本身，里面的服务器和子文件夹移到上一层。
func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	tx, err := s.st.db.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var parent int64
	if err := tx.QueryRow(`SELECT parent_id FROM folders WHERE id = ?`, id).Scan(&parent); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "文件夹不存在")
		return
	}
	for _, q := range []string{`UPDATE hosts SET folder_id = ? WHERE folder_id = ?`, `UPDATE folders SET parent_id = ? WHERE parent_id = ?`} {
		if _, err := tx.Exec(q, parent, id); err != nil {
			s.fail(w, err)
			return
		}
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE id = ?`, id); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// moveHost 只换文件夹，不影响开着的连接。
func (s *Server) moveHost(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		FolderID int64 `json:"folder_id"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if err := s.st.checkFolder(body.FolderID, 0); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if _, err := s.st.db.Exec(`UPDATE hosts SET folder_id = ? WHERE id = ?`, body.FolderID, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// sysInfoScript 每行输出 名称<Tab>内容，取不到的不输出。
const sysInfoScript = `export LC_ALL=C
p() { [ -n "$2" ] && printf '%s\t%s\n' "$1" "$2"; }
p 主机名 "$(hostname 2>/dev/null || uname -n)"
p 系统 "$(. /etc/os-release 2>/dev/null; echo "$PRETTY_NAME")"
p 内核 "$(uname -srm)"
p 虚拟化 "$(systemd-detect-virt 2>/dev/null)"
p CPU "$(sed -n 's/^model name[^:]*: *//p' /proc/cpuinfo 2>/dev/null | head -n 1)"
p 核数 "$(nproc 2>/dev/null)"
p 内存 "$(awk '/^MemTotal/{printf "%.1f GB", $2/1048576}' /proc/meminfo 2>/dev/null)"
p 交换 "$(awk '/^SwapTotal/{printf "%.1f GB", $2/1048576}' /proc/meminfo 2>/dev/null)"
command -v nvidia-smi >/dev/null 2>&1 && nvidia-smi --query-gpu=name,memory.total,driver_version --format=csv,noheader 2>/dev/null | while read -r l; do p 显卡 "$l"; done
command -v ip >/dev/null 2>&1 && ip -o addr show scope global 2>/dev/null | awk '{print $2 "\t" $4}' | while read -r i a; do p "网卡 $i" "$a"; done
p 时间 "$(date '+%Y-%m-%d %H:%M:%S %Z')"
p 登录用户 "$(id -un 2>/dev/null)"
true
`

func (s *Server) sysInfo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out, errOut, err := s.runOn(ctx, id, "exec sh -c "+shellQuote(sysInfoScript), nil)
	if err != nil {
		msg := err.Error()
		if l := firstLine(errOut); l != "" {
			msg = l
		}
		writeError(w, http.StatusBadGateway, "SSH", msg)
		return
	}
	items := [][2]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "\t"); ok {
			items = append(items, [2]string{k, v})
		}
	}
	writeJSON(w, map[string]any{"items": items})
}
