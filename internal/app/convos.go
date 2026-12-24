package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// 一个文件夹里可以有很多对话，每个对话是 omp 的一个会话文件，打开着的各有一个 omp 进程。
// 对话编号由 kshell 定（omp --session-id），所以新建和继续是同一种启动方式。

const (
	convoHeadLines = 200
	heldFor        = 30 * time.Second
	previewCount   = 8
	previewRunes   = 1200
)

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type convo struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Updated int64  `json:"updated"`
	State   string `json:"state"`   // 空 = 没打开；starting / idle / busy；held = 别处的 omp 在用
	Session string `json:"session"` // 打开着时的终端会话号

	path string
	cwd  string
}

type convoCache struct {
	mu     sync.Mutex
	heads  map[string]convoHead
	held   map[string]bool
	heldAt time.Time
	heldOf string
}

type convoHead struct {
	size  int64
	mtime time.Time
	c     convo
}

func messageText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var out []string
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}

type sessionLine struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	ID      string `json:"id"`
	Cwd     string `json:"cwd"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// readConvo 从会话文件开头读出编号、目录和标题；没起标题就用第一句话。
func readConvo(path string) (c convo, err error) {
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	first := ""
	r := bufio.NewReader(f)
	for i := 0; i < convoHeadLines && (c.ID == "" || c.Title == "" && first == ""); i++ {
		line, err := r.ReadBytes('\n')
		var l sessionLine
		if json.Unmarshal(line, &l) == nil {
			switch {
			case l.Type == "title" && l.Title != "":
				c.Title = l.Title
			case l.Type == "session":
				c.ID, c.cwd = l.ID, l.Cwd
			case l.Type == "message" && l.Message.Role == "user":
				first = messageText(l.Message.Content)
			}
		}
		if err != nil {
			break
		}
	}
	if c.ID == "" {
		return c, errors.New("不是会话文件")
	}
	if c.Title == "" {
		c.Title = first
	}
	c.Title = truncRunes(strings.Join(strings.Fields(c.Title), " "), 120)
	c.path = path
	return c, nil
}

func ompSessionsDir() string {
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		return filepath.Join(d, "sessions")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".omp", "agent", "sessions")
}

// savedConvos 列出文件夹里存过的对话。omp 的归档目录名里带着文件夹名，而文件夹名是 UUID。
func (s *Server) savedConvos(id int64) ([]convo, error) {
	h, err := s.st.Host(id)
	if err != nil {
		return nil, err
	}
	if h.AgentDir == "" {
		return nil, nil
	}
	root, err := s.agentRoot()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, h.AgentDir)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	pattern := filepath.Join(ompSessionsDir(), "*"+h.AgentDir+"*", "*.jsonl")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	s.convos.mu.Lock()
	defer s.convos.mu.Unlock()
	var out []convo
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		head, ok := s.convos.heads[f]
		if !ok || head.size != info.Size() || !head.mtime.Equal(info.ModTime()) {
			c, err := readConvo(f)
			if err != nil {
				continue
			}
			c.Updated = info.ModTime().UnixMilli()
			if real, err := filepath.EvalSymlinks(c.cwd); err == nil {
				c.cwd = real
			}
			head = convoHead{info.Size(), info.ModTime(), c}
			s.convos.heads[f] = head
		}
		if head.c.cwd == dir {
			out = append(out, head.c)
		}
	}
	return out, nil
}

func (s *Server) savedConvo(id int64, cid string) (convo, bool) {
	all, _ := s.savedConvos(id)
	for _, c := range all {
		if c.ID == cid {
			return c, true
		}
	}
	return convo{}, false
}

// heldElsewhere 问 omp 哪些对话正被别的 omp 用着（比如用户自己在终端里开的）。
func (s *Server) heldElsewhere(ids []string, fresh bool) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	key := strings.Join(ids, " ")
	s.convos.mu.Lock()
	defer s.convos.mu.Unlock()
	if !fresh && s.convos.heldOf == key && time.Since(s.convos.heldAt) < heldFor {
		return s.convos.held
	}
	held := map[string]bool{}
	if omp, err := findOmp(); err == nil {
		ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, omp, append([]string{"session", "lease", "--json", "--"}, ids...)...).Output()
		var r struct {
			Held []string `json:"held"`
		}
		if err != nil || json.Unmarshal(out, &r) != nil {
			log.Printf("查对话占用情况失败: %v", err)
		}
		for _, id := range r.Held {
			held[id] = true
		}
	}
	s.convos.held, s.convos.heldOf, s.convos.heldAt = held, key, time.Now()
	return held
}

// agentSessions 列出一台服务器打开着的对话。
func (s *Server) agentSessions(id int64) []*termSession {
	s.tm.mu.Lock()
	defer s.tm.mu.Unlock()
	var out []*termSession
	for _, ts := range s.tm.sessions {
		if ts.agent && ts.hostID == id {
			out = append(out, ts)
		}
	}
	return out
}

func (s *Server) convoOf(ts *termSession) string {
	s.tm.mu.Lock()
	defer s.tm.mu.Unlock()
	return ts.convo
}

func (s *Server) liveConvo(id int64, cid string) *termSession {
	for _, ts := range s.agentSessions(id) {
		if s.convoOf(ts) == cid {
			return ts
		}
	}
	return nil
}

func (ts *termSession) agentState() string {
	switch {
	case ts.busy.Load():
		return "busy"
	case ts.online.Load():
		return "idle"
	}
	return "starting"
}

func (s *Server) listConvos(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	list, err := s.convosOf(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"convos": list})
}

// convosOf 列出一台服务器的所有对话和它们的状态，最近动过的在前。
func (s *Server) convosOf(id int64) ([]convo, error) {
	list, err := s.savedConvos(id)
	if err != nil {
		return nil, err
	}
	live := map[string]*termSession{}
	for _, ts := range s.agentSessions(id) {
		cid := s.convoOf(ts)
		live[cid] = ts
		if !slices.ContainsFunc(list, func(c convo) bool { return c.ID == cid }) {
			list = append(list, convo{ID: cid, Title: "", Updated: ts.created.UnixMilli()})
		}
	}
	var idle []string
	for _, c := range list {
		if live[c.ID] == nil {
			idle = append(idle, c.ID)
		}
	}
	slices.Sort(idle)
	held := s.heldElsewhere(idle, false)
	out := []convo{}
	for _, c := range list {
		if ts := live[c.ID]; ts != nil {
			c.State, c.Session = ts.agentState(), ts.id
		} else if held[c.ID] {
			c.State = "held"
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b convo) int {
		if d := b.Updated - a.Updated; d != 0 {
			return int(d / max(d, -d))
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

type convoMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// previewConvo 返回对话最后几句。
func (s *Server) previewConvo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	last := []convoMessage{}
	if c, ok := s.savedConvo(id, r.PathValue("cid")); ok {
		var err error
		if last, err = c.messages(); err != nil && !errors.Is(err, os.ErrNotExist) { // 可能刚被删掉
			s.fail(w, err)
			return
		}
	}
	writeJSON(w, map[string]any{"messages": last})
}

// messages 读出对话最后几句，只算用户和 omp 说的话。
func (c convo) messages() ([]convoMessage, error) {
	last := []convoMessage{}
	f, err := os.Open(c.path)
	if err != nil {
		return last, err
	}
	defer f.Close()
	rd := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := rd.ReadBytes('\n')
		var l sessionLine
		if bytes.Contains(line, []byte(`"message"`)) && json.Unmarshal(line, &l) == nil && l.Type == "message" &&
			(l.Message.Role == "user" || l.Message.Role == "assistant") {
			if text := strings.TrimSpace(messageText(l.Message.Content)); text != "" {
				if short := truncRunes(text, previewRunes); short != text {
					text = short + "……"
				}
				last = append(last, convoMessage{l.Message.Role, text})
				last = last[max(0, len(last)-previewCount):]
			}
		}
		if err == io.EOF {
			return last, nil
		}
		if err != nil {
			return last, err
		}
	}
}

// deleteConvo 删掉一个对话；它的 omp 还开着就先结束。
func (s *Server) deleteConvo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	cid := r.PathValue("cid")
	s.agentMu.Lock()
	defer s.agentMu.Unlock()
	ts := s.liveConvo(id, cid)
	if ts != nil {
		ts.kill("对话已删除")
		for i := 0; i < 80 && s.liveConvo(id, cid) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if s.liveConvo(id, cid) != nil {
			writeError(w, http.StatusConflict, "IN_USE", "它的 omp 还没退出，过一会儿再删")
			return
		}
	}
	c, ok := s.savedConvo(id, cid)
	if !ok {
		if ts == nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "没有这个对话")
			return
		}
		writeJSON(w, map[string]bool{"ok": true}) // 一句话没说过，没有文件
		return
	}
	held := s.heldElsewhere([]string{cid}, true)[cid]
	for i := 0; i < 5 && held && ts != nil; i++ { // 刚结束的 omp 可能还没交还占用
		time.Sleep(300 * time.Millisecond)
		held = s.heldElsewhere([]string{cid}, true)[cid]
	}
	if held {
		writeError(w, http.StatusConflict, "IN_USE", "对话正被别处的 omp 使用，先在那边退出")
		return
	}
	if err := os.Remove(c.path); err != nil {
		s.fail(w, err)
		return
	}
	// 旁边同名的文件夹是它的附件
	if err := os.RemoveAll(strings.TrimSuffix(c.path, ".jsonl")); err != nil {
		s.fail(w, err)
		return
	}
	log.Printf("删除对话 %s", c.path)
	writeJSON(w, map[string]bool{"ok": true})
}
