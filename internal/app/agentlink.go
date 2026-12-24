package app

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"
)

// kshell 启动 omp 时带上扩展 omp-link.ts，它经 POST /agentlink/{服务器编号}/state 报告
// omp 忙不忙、正开着哪个对话，经 GET …/next 长轮询领群发的消息（batch.go）。
// 请求头 X-Kshell-Omp 说明是哪个 omp 进程。

//go:embed omp-link.ts
var ompLink []byte

// agentAuth 认出是哪台服务器的 omp 在说话。
func (s *Server) agentAuth(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return 0, false
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(tok), []byte(s.agentToken(id))) != 1 {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "令牌不对")
		return 0, false
	}
	return id, true
}

// linkCaller 找到发来请求的 omp 进程。
func (s *Server) linkCaller(w http.ResponseWriter, r *http.Request) *termSession {
	id, ok := s.agentAuth(w, r)
	if !ok {
		return nil
	}
	for _, ts := range s.agentSessions(id) {
		if ts.inst == r.Header.Get("X-Kshell-Omp") {
			return ts
		}
	}
	writeError(w, http.StatusNotFound, "NOT_FOUND", "不是 kshell 开的 omp")
	return nil
}

func (s *Server) linkState(w http.ResponseWriter, r *http.Request) {
	ts := s.linkCaller(w, r)
	if ts == nil {
		return
	}
	var body struct {
		Busy    bool   `json:"busy"`
		Session string `json:"session"`
		Item    int64  `json:"item"` // 群发的消息
		State   string `json:"state"`
		Reply   string `json:"reply"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式不对")
		return
	}
	ts.online.Store(true)
	ts.busy.Store(body.Busy)
	if uuidRe.MatchString(body.Session) {
		s.tm.mu.Lock()
		ts.convo = body.Session
		s.tm.mu.Unlock()
	}
	ok := true
	if body.Item != 0 {
		var err error
		if ok, err = s.batches.report(ts, body.Item, body.State, body.Reply); err != nil {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
			return
		}
	}
	writeJSON(w, map[string]bool{"ok": ok})
}
