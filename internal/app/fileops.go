package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

// 文件夹和改名操作，以及整个文件夹打包下载。

// readAhead 把 SFTP 文件包成大块读取：一次要 4 MB，由 sftp 库并发取回，
// 延迟高的线路上下载不会被“一问一答”拖慢。
type readAhead struct {
	f  *sftp.File
	br *bufio.Reader
}

func newReadAhead(f *sftp.File) *readAhead {
	return &readAhead{f: f, br: bufio.NewReaderSize(f, 4<<20)}
}

func (r *readAhead) Read(p []byte) (int, error) { return r.br.Read(p) }

func (r *readAhead) Seek(off int64, whence int) (int64, error) {
	if whence == io.SeekCurrent {
		off -= int64(r.br.Buffered())
	}
	n, err := r.f.Seek(off, whence)
	r.br.Reset(r.f)
	return n, err
}

// newPath 读出 body 里的 path，检查上级目录之外的东西都不动：已经存在就拒绝。
func (s *Server) newPath(w http.ResponseWriter, r *http.Request, c *sftp.Client, p string) (string, bool) {
	p, err := cleanRemote(p)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return "", false
	}
	switch _, err := c.Lstat(p); {
	case err == nil:
		writeError(w, http.StatusConflict, "EXISTS", path.Base(p)+" 已经存在")
		return "", false
	case !errors.Is(err, fs.ErrNotExist):
		s.fileErr(w, err)
		return "", false
	}
	return p, true
}

func (s *Server) makeDir(w http.ResponseWriter, r *http.Request) {
	s.makeEntry(w, r, func(c *sftp.Client, p string) error { return c.Mkdir(p) })
}

func (s *Server) makeFile(w http.ResponseWriter, r *http.Request) {
	s.makeEntry(w, r, func(c *sftp.Client, p string) error {
		f, err := c.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return err
		}
		return f.Close()
	})
}

func (s *Server) makeEntry(w http.ResponseWriter, r *http.Request, create func(*sftp.Client, string) error) {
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
	c, release, err := s.sftpLease(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
		return
	}
	defer release()
	p, ok := s.newPath(w, r, c, body.Path)
	if !ok {
		return
	}
	if err := create(c, p); err != nil {
		s.fileErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"path": p})
}

// renameFile 改名或移动，目标已经存在就拒绝。
func (s *Server) renameFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	from, err := cleanRemote(body.From)
	if err != nil || from == "/" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "原路径不对")
		return
	}
	c, release, err := s.sftpLease(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
		return
	}
	defer release()
	to, ok := s.newPath(w, r, c, body.To)
	if !ok {
		return
	}
	if err := c.Rename(from, to); err != nil {
		s.fileErr(w, err)
		return
	}
	log.Printf("服务器 %d 改名 %s → %s", id, from, to)
	writeJSON(w, map[string]string{"path": to})
}

const moveMax = 1000

// moveFiles 把几个文件或文件夹移进文件夹 to。先查完重名再动手；重名的文件带 overwrite 才覆盖，
// 文件夹重名一律拒绝，不合并。要跨磁盘的那些交给后台（movejob.go），回答里的 job 是任务编号。
func (s *Server) moveFiles(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		From      []string `json:"from"`
		To        string   `json:"to"`
		Overwrite bool     `json:"overwrite"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", msg) }
	if len(body.From) == 0 || len(body.From) > moveMax {
		bad(fmt.Sprintf("一次可以移动 1–%d 项", moveMax))
		return
	}
	// 名字首尾可能有空格，不能用 cleanRemote
	for _, p := range append([]string{body.To}, body.From...) {
		if !strings.HasPrefix(p, "/") {
			bad("路径要以 / 开头")
			return
		}
	}
	c, release, err := s.sftpLease(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
		return
	}
	defer release()
	to, err := c.RealPath(path.Clean(body.To))
	if err != nil {
		s.fileErr(w, err)
		return
	}
	if st, err := c.Stat(to); err != nil {
		s.fileErr(w, err)
		return
	} else if !st.IsDir() {
		bad("只能移动到文件夹里")
		return
	}

	var moves, across []moveItem
	var files, dirs []string
	parents := map[string]string{}
	seen := map[string]bool{}
	for _, p := range body.From {
		p = path.Clean(p)
		if p == "/" {
			bad("不能移动根目录")
			return
		}
		dir, name := path.Dir(p), path.Base(p)
		if _, ok := parents[dir]; !ok {
			if parents[dir], err = c.RealPath(dir); err != nil {
				s.fileErr(w, err)
				return
			}
		}
		from, dest := path.Join(parents[dir], name), path.Join(to, name)
		if from == dest {
			bad(name + " 已经在这个文件夹里")
			return
		}
		if seen[dest] {
			bad("选中的项目里有重名的 " + name)
			return
		}
		seen[dest] = true
		if to == from || strings.HasPrefix(to, from+"/") {
			bad("不能把 " + name + " 移动到它自己里面")
			return
		}
		src, err := c.Lstat(from)
		if err != nil {
			s.fileErr(w, err)
			return
		}
		m := moveItem{from: from, to: dest}
		if old, err := c.Lstat(dest); err == nil {
			m.replace = true
			// 指向文件夹的链接也算文件夹，mv 会移进它里面
			target, err := c.Stat(dest)
			if src.IsDir() || old.IsDir() || err == nil && target.IsDir() {
				dirs = append(dirs, name)
			} else {
				files = append(files, name)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			s.fileErr(w, err)
			return
		}
		moves = append(moves, m)
	}
	var sources []string
	for _, m := range moves {
		sources = append(sources, m.from)
	}
	if p := s.moves.busy(id, sources); p != "" {
		writeError(w, http.StatusConflict, "BUSY", path.Base(p)+" 正在移动，等它做完")
		return
	}
	if len(dirs) > 0 {
		writeError(w, http.StatusConflict, "EXISTS_DIR", to+" 里已经有 "+someNames(dirs)+"，文件夹重名不能覆盖，先改名")
		return
	}
	if len(files) > 0 && !body.Overwrite {
		writeError(w, http.StatusConflict, "EXISTS", to+" 里已经有 "+someNames(files))
		return
	}

	moved := 0
	for _, m := range moves {
		rename := c.Rename
		if m.replace {
			rename = c.PosixRename
		}
		err := rename(m.from, m.to)
		if err != nil && !errors.Is(err, fs.ErrPermission) {
			// 多半是跨磁盘。原来的位置要能删才值得拷
			if _, _, err = s.runOn(r.Context(), id, shScript(`[ -w "$1" ]`, path.Dir(m.from)), nil); err == nil {
				across = append(across, m)
				continue
			}
			err = errors.New("原来的文件夹不能写")
		}
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				err = errors.New("没有权限")
			}
			msg := path.Base(m.from) + " 移动失败：" + err.Error()
			if moved > 0 {
				msg = fmt.Sprintf("已移动 %d 项，%s", moved, msg)
			}
			writeError(w, http.StatusBadGateway, "FILE", msg)
			return
		}
		moved++
		log.Printf("服务器 %d 移动 %s → %s", id, m.from, m.to)
	}
	job := ""
	if len(across) > 0 {
		job = s.startMove(id, to, across)
	}
	writeJSON(w, map[string]any{"path": to, "moved": moved, "job": job})
}

func someNames(names []string) string {
	if len(names) > 3 {
		return fmt.Sprintf("%s 等 %d 项", strings.Join(names[:3], "、"), len(names))
	}
	return strings.Join(names, "、")
}

// removeTree 删除整个文件夹。用 rm 而不是逐个 SFTP 删除，文件多时快得多；rm 不跟随链接。
func (s *Server) removeTree(ctx context.Context, id int64, p string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	_, errOut, err := s.runOn(ctx, id, "rm -rf -- "+shellQuote(p), nil)
	if err != nil {
		if msg := firstLine(errOut); msg != "" {
			return errors.New(msg)
		}
	}
	return err
}

// archiveDir 把文件夹在服务器上打成 tar.gz，边打边下载。
func (s *Server) archiveDir(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := cleanRemote(r.URL.Query().Get("path"))
	if err != nil || p == "/" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "路径不对")
		return
	}
	sess, _, release, err := s.openSession(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
		return
	}
	defer release()
	defer sess.Close()
	stop := context.AfterFunc(r.Context(), func() { sess.Close() })
	defer stop()
	out, err := sess.StdoutPipe()
	if err != nil {
		s.fail(w, err)
		return
	}
	var errb tailBuffer
	sess.Stderr = &errb
	// tar 退出码 1 只是说打包时有文件在变，包是完整的。
	cmd := "[ -d " + shellQuote(p) + " ] || { echo 文件夹不存在 >&2; exit 3; }; tar czf - -C " + shellQuote(path.Dir(p)) +
		" -- " + shellQuote(path.Base(p)) + "; rc=$?; [ $rc -eq 1 ] && rc=0; exit $rc"
	if err := sess.Start(cmd); err != nil {
		writeError(w, http.StatusBadGateway, "SSH", err.Error())
		return
	}
	// 等到第一批数据再发响应头，打包一开始就失败时还能报错。
	br := bufio.NewReaderSize(out, 256<<10)
	if _, err := br.Peek(1); err != nil {
		_ = sess.Wait()
		writeError(w, http.StatusBadGateway, "FILE", "打包失败："+firstLine(errb.String()))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p) + ".tar.gz"}))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	_, err = io.Copy(w, br)
	if werr := sess.Wait(); err == nil {
		err = werr
	}
	if err != nil {
		log.Printf("服务器 %d 打包下载 %s 没有完成: %v %s", id, p, err, firstLine(errb.String()))
		// 中断连接，浏览器才知道文件不完整。
		panic(http.ErrAbortHandler)
	}
}
