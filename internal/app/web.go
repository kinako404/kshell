package app

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync"
)

// web 是前端（原生 JS 模块），打包进二进制。
//
//go:embed web
var webFS embed.FS

type Server struct {
	ctx     context.Context
	addr    string // 监听地址
	dataDir string // 绝对路径
	st      *Store
	auth    *Auth
	pool    sshPool
	fp      sftpPool
	tm      termManager
	sm      monManager
	fw      forwardManager

	agentMu sync.Mutex // 管 agent 的文件夹和启动
	convos  convoCache
	batches *batchManager
	moves   moveJobs
	tun     *tunnelManager
}

func newServer(ctx context.Context, addr, dataDir string, st *Store, auth *Auth) *Server {
	batches := newBatchManager()
	tun := newTunnelManager()
	auth.onLock = func() {
		batches.lockdown()
		tun.lockdown()
	}
	return &Server{ctx: ctx, addr: addr, dataDir: dataDir,
		convos: convoCache{heads: map[string]convoHead{}}, batches: batches, tun: tun, st: st, auth: auth,
		pool: sshPool{conns: map[int64][]*sshConn{}},
		fp:   sftpPool{all: map[int64]*sftpShared{}},
		fw:   forwardManager{runs: map[int64]*forwardRun{}},
	}
}

func (s *Server) routes() http.Handler {
	root, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	static := http.FileServerFS(root)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/vendor/codemirror/chunks/") { // 文件名带内容哈希
			h.Set("Cache-Control", "max-age=31536000, immutable")
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		static.ServeHTTP(w, r)
	})
	// /api/ 下除了登录相关的三个，都由 guardAPI 拦着要登录。
	mux.HandleFunc("GET /api/session", s.auth.session)
	mux.HandleFunc("POST /api/login", s.auth.authenticate)
	mux.HandleFunc("POST /api/logout", s.auth.logout)
	mux.HandleFunc("POST /api/settings/password", s.auth.authenticate)
	mux.HandleFunc("GET /api/security", s.auth.devices)
	mux.HandleFunc("POST /api/security", s.auth.authenticate)
	mux.HandleFunc("POST /api/security/activity", s.auth.activity)
	mux.HandleFunc("POST /api/security/revoke", s.auth.revoke)
	mux.HandleFunc("GET /api/settings/prefs", s.prefsGet)
	mux.HandleFunc("PUT /api/settings/prefs", s.prefsPut)

	mux.HandleFunc("GET /api/hosts", s.listHosts)
	mux.HandleFunc("POST /api/hosts", s.saveHost)
	mux.HandleFunc("POST /api/hosts/test", s.testHost)
	mux.HandleFunc("PUT /api/hosts/{id}", s.saveHost)
	mux.HandleFunc("DELETE /api/hosts/{id}", s.deleteHost)
	mux.HandleFunc("DELETE /api/hosts/{id}/hostkey", s.forgetHostKey)
	mux.HandleFunc("PUT /api/hosts/{id}/folder", s.moveHost)
	mux.HandleFunc("PUT /api/hosts/{id}/tags", s.tagHost)
	mux.HandleFunc("GET /api/hosts/{id}/monitor", s.sysMonitor)
	mux.HandleFunc("GET /api/hosts/{id}/sysinfo", s.sysInfo)
	mux.HandleFunc("POST /api/folders", s.saveFolder)
	mux.HandleFunc("PUT /api/folders/{id}", s.saveFolder)
	mux.HandleFunc("DELETE /api/folders/{id}", s.deleteFolder)
	mux.HandleFunc("GET /api/keys", s.listKeys)
	mux.HandleFunc("POST /api/keys", s.addKey)
	mux.HandleFunc("DELETE /api/keys/{id}", s.deleteKey)

	mux.HandleFunc("GET /api/autoroute", s.autoRouteGet)
	mux.HandleFunc("PUT /api/autoroute", s.autoRoutePut)
	mux.HandleFunc("POST /api/autoroute/test", s.autoRouteTest)
	mux.HandleFunc("GET /api/proxies", s.listProxies)
	mux.HandleFunc("POST /api/proxies", s.saveProxy)
	mux.HandleFunc("PUT /api/proxies/{id}", s.saveProxy)
	mux.HandleFunc("DELETE /api/proxies/{id}", s.deleteProxy)

	mux.HandleFunc("GET /api/term/{id}/ws", s.terminal)
	mux.HandleFunc("GET /api/term/{id}/check", s.termCheck)
	mux.HandleFunc("GET /api/term/sessions", s.termSessions)
	mux.HandleFunc("DELETE /api/term/sessions/{sid}", s.termClose)
	mux.HandleFunc("GET /api/agent/{id}/ws", s.agentTerminal)
	mux.HandleFunc("GET /api/agent/{id}/convos", s.listConvos)
	mux.HandleFunc("GET /api/agent/{id}/convos/{cid}", s.previewConvo)
	mux.HandleFunc("DELETE /api/agent/{id}/convos/{cid}", s.deleteConvo)
	mux.HandleFunc("GET /api/agent/batch", s.batchList)
	mux.HandleFunc("POST /api/agent/batch", s.batchSend)
	mux.HandleFunc("POST /api/agent/batch/{id}/stop", s.batchStop)
	mux.HandleFunc("GET /api/agent/settings", s.agentSettingsGet)
	mux.HandleFunc("PUT /api/agent/settings", s.agentSettingsPut)
	mux.HandleFunc("GET /api/mcp", s.mcpSettingsGet)
	mux.HandleFunc("PUT /api/mcp", s.mcpSettingsPut)
	mux.HandleFunc("POST /api/mcp/token", s.mcpTokenReset)
	mux.HandleFunc("GET /api/mcp/codes", s.mcpCodesGet)
	mux.HandleFunc("POST /api/mcp/codes", s.mcpCodeAdd)
	mux.HandleFunc("DELETE /api/mcp/codes/{id}", s.mcpCodeDelete)
	mux.HandleFunc("GET /api/quickcmds", s.quickCmdsGet)
	mux.HandleFunc("PUT /api/quickcmds", s.quickCmdsPut)

	mux.HandleFunc("GET /api/files/{id}/list", s.listFiles)
	mux.HandleFunc("GET /api/files/{id}/favs", s.listFavs)
	mux.HandleFunc("POST /api/files/{id}/favs", s.addFav)
	mux.HandleFunc("DELETE /api/files/{id}/favs", s.deleteFav)
	mux.HandleFunc("GET /api/files/{id}/raw", s.rawFile)
	mux.HandleFunc("GET /api/files/{id}/archive", s.archiveDir)
	mux.HandleFunc("POST /api/files/{id}/upload", s.uploadFiles)
	mux.HandleFunc("POST /api/files/{id}/mkdir", s.makeDir)
	mux.HandleFunc("POST /api/files/{id}/touch", s.makeFile)
	mux.HandleFunc("POST /api/files/{id}/rename", s.renameFile)
	mux.HandleFunc("POST /api/files/{id}/move", s.moveFiles)
	mux.HandleFunc("GET /api/files/{id}/moves", s.listMoves)
	mux.HandleFunc("DELETE /api/files/{id}/moves/{job}", s.cancelMove)
	mux.HandleFunc("DELETE /api/files/{id}/file", s.deleteFile)
	mux.HandleFunc("POST /api/files/{id}/chmod", s.chmodFile)
	mux.HandleFunc("GET /api/files/{id}/text", s.readText)
	mux.HandleFunc("PUT /api/files/{id}/text", s.writeText)

	mux.HandleFunc("GET /tunnel", s.tunnel) // 组网客户端用自己的令牌
	mux.HandleFunc("POST /api/clients", s.addClient)
	mux.HandleFunc("DELETE /api/clients/{id}", s.deleteClient)
	mux.HandleFunc("GET /api/forwards", s.listForwards)
	mux.HandleFunc("POST /api/forwards", s.addForward)
	mux.HandleFunc("PUT /api/forwards/{id}", s.switchForward)
	mux.HandleFunc("DELETE /api/forwards/{id}", s.deleteForward)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "接口不存在")
	})
	// 不在 /api/ 下：omp 没有登录 cookie，用自己的令牌
	mux.HandleFunc("POST /mcp/{id}", s.mcp)
	mux.HandleFunc("POST /mcp", s.mcpOpen)
	mux.HandleFunc("GET /mcp/file", s.mcpFileGet)
	mux.HandleFunc("PUT /mcp/file", s.mcpFilePut)
	mux.HandleFunc("GET /agentlink/{id}/next", s.linkNext)
	mux.HandleFunc("POST /agentlink/{id}/state", s.linkState)
	notAllowed := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) }
	mux.HandleFunc("/mcp", notAllowed)
	mux.HandleFunc("/mcp/", notAllowed)
	return csrf(s.auth.guardAPI(mux))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("写响应出错: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	log.Printf("请求出错: %v", err)
	writeError(w, http.StatusInternalServerError, "INTERNAL", err.Error())
}
