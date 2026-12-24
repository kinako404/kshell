package app

import "net/http"

// 界面设置，存在服务端，所有浏览器共用。

type Prefs struct {
	Theme        string `json:"theme"`         // system / dark / light
	ConfirmClose bool   `json:"confirm_close"` // 关终端标签前先问
	Reconnect    bool   `json:"reconnect"`     // SSH 断开后自动重连
	ReconnectMin int    `json:"reconnect_min"` // 最多重连多少分钟，0 = 不限

	AgentTerminal bool `json:"agent_terminal"` // agent 的命令在用户开着的终端里执行
}

func (s *Server) prefs() (Prefs, error) {
	p := Prefs{Theme: "system", ConfirmClose: true, Reconnect: true, ReconnectMin: 10, AgentTerminal: true}
	_, err := s.st.Get("prefs", &p)
	return p, err
}

func (s *Server) prefsGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.prefs()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, p)
}

func (s *Server) prefsPut(w http.ResponseWriter, r *http.Request) {
	p, err := s.prefs() // 还没刷新的网页不会带上新加的设置，没带的保持原样
	if err != nil {
		s.fail(w, err)
		return
	}
	if !decodeBody(w, r, &p) {
		return
	}
	if p.Theme != "dark" && p.Theme != "light" {
		p.Theme = "system"
	}
	if p.ReconnectMin < 0 || p.ReconnectMin > 1440 {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "重连时间上限要在 0 到 1440 分钟之间")
		return
	}
	if err := s.st.Set("prefs", p); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, p)
}
