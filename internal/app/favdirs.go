package app

import (
	"fmt"
	"net/http"
	"path"
	"strings"
)

// 收藏的文件夹（文件列表右下角“收藏”）：每台服务器各一份，所有浏览器共用。

const maxFavDirs = 200

const favDirsSchema = `
CREATE TABLE IF NOT EXISTS fav_dirs (
	id INTEGER PRIMARY KEY AUTOINCREMENT, host_id INTEGER NOT NULL, path TEXT NOT NULL, UNIQUE (host_id, path)
);
`

func (s *Store) favDirs(hostID int64) ([]string, error) {
	rs, err := s.db.Query(`SELECT path FROM fav_dirs WHERE host_id = ? ORDER BY id`, hostID)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []string{}
	for rs.Next() {
		var p string
		if err := rs.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rs.Err()
}

func (s *Server) listFavs(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	list, err := s.st.favDirs(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"favs": list})
}

func (s *Server) addFav(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", msg) }
	if !strings.HasPrefix(body.Path, "/") || len(body.Path) > 4096 {
		bad("路径要以 / 开头")
		return
	}
	if _, err := s.st.Host(id); err != nil {
		bad(err.Error())
		return
	}
	list, err := s.st.favDirs(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(list) >= maxFavDirs {
		bad(fmt.Sprintf("一台服务器最多收藏 %d 个文件夹", maxFavDirs))
		return
	}
	if _, err := s.st.db.Exec(`INSERT OR IGNORE INTO fav_dirs (host_id, path) VALUES (?, ?)`, id, path.Clean(body.Path)); err != nil {
		s.fail(w, err)
		return
	}
	s.listFavs(w, r)
}

func (s *Server) deleteFav(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.st.db.Exec(`DELETE FROM fav_dirs WHERE host_id = ? AND path = ?`, id, r.URL.Query().Get("path")); err != nil {
		s.fail(w, err)
		return
	}
	s.listFavs(w, r)
}
