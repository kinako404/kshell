package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// 绑定 agent：服务器开启后，在母目录下有一个自己的文件夹，omp 就在里面跑，对话按文件夹
// 归档，所以每台服务器的对话是分开的。omp 跑在 kshell 这台机器上，经 mcp.go 的工具操作
// 服务器、往用户开着的终端里打字。一个文件夹里可以有多个对话（convos.go），
// 几个标签打开同一个对话时看到的是同一个 omp。

const (
	agentDetachKeep = 24 * time.Hour
	agentBlankKeep  = 5 * time.Minute // 新建了却一句话没说的
)

type agentSettings struct {
	Root string `json:"root"`
}

func defaultAgentRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/root"
	}
	return filepath.Join(home, "kshell-agents")
}

func (s *Server) agentRoot() (string, error) {
	a := agentSettings{Root: defaultAgentRoot()}
	_, err := s.st.Get("agent", &a)
	return a.Root, err
}

func findOmp() (string, error) {
	if p, err := exec.LookPath("omp"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{filepath.Join(home, ".local/bin/omp"), filepath.Join(home, ".bun/bin/omp"), "/usr/local/bin/omp"} {
		if p, err := exec.LookPath(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("kshell 这台机器上没找到 omp，先装好它")
}

// agentDir 返回服务器的专属文件夹，名字是第一次用时随机定的 UUID：服务器的名称、地址、
// 端口、用户名都可能重复或者改掉，不能拿来认文件夹。调用时要拿着 agentMu。
func (s *Server) agentDir(h *Host) (string, error) {
	root, err := s.agentRoot()
	if err != nil {
		return "", err
	}
	if h.AgentDir == "" {
		name := newUUID()
		if _, err := s.st.db.Exec(`UPDATE hosts SET agent_dir = ? WHERE id = ?`, name, h.ID); err != nil {
			return "", err
		}
		h.AgentDir = name
	}
	return filepath.Join(root, h.AgentDir), nil
}

// renameAgentDirs 把早先按服务器名称起名的文件夹改成 UUID，对话一起跟过去。
func (s *Server) renameAgentDirs() {
	s.agentMu.Lock()
	defer s.agentMu.Unlock()
	hosts, err := s.st.Hosts()
	if err != nil {
		log.Printf("读取服务器列表失败: %v", err)
		return
	}
	root, err := s.agentRoot()
	if err != nil {
		log.Printf("读取 Agent 母目录失败: %v", err)
		return
	}
	for _, h := range hosts {
		if h.AgentDir == "" || uuidRe.MatchString(h.AgentDir) {
			continue
		}
		name := newUUID()
		from, to := filepath.Join(root, h.AgentDir), filepath.Join(root, name)
		if _, err := os.Lstat(from); err == nil {
			if err := s.ompMove(from, to); err != nil {
				log.Printf("agent 文件夹改名失败，先用旧名字: %v", err)
				continue
			}
			log.Printf("agent 文件夹 %s 改名为 %s", from, to)
		}
		if _, err := s.st.db.Exec(`UPDATE hosts SET agent_dir = ? WHERE id = ?`, name, h.ID); err != nil {
			log.Printf("记录 agent 文件夹失败: %v", err)
		}
	}
}

// ompMove 用 omp mv 搬文件夹，omp 归档的对话会跟着改路径。
func (s *Server) ompMove(from, to string) error {
	omp, err := findOmp()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, omp, "mv", from, to).CombinedOutput()
	if err != nil {
		return fmt.Errorf("搬 %s 失败：%s", from, firstLine(string(out)+"\n"+err.Error()))
	}
	return nil
}

const (
	agentDocBegin = "<!-- kshell:begin 这一段由 kshell 维护，每次打开都会重写；自己的内容写在外面 -->"
	agentDocEnd   = "<!-- kshell:end -->"
)

func agentDoc(h Host, inTerm bool) string {
	run := "在服务器上执行命令，拿到输出和退出码。用户看不到。查资料、改配置、干活都用它。"
	show := `在用户眼前的终端里打字，用户看得到。主要用来演示最终结果：事情做完、
  用 run 确认没问题之后，在终端里敲一条能说明结果的命令。干活的中间步骤不要在这里敲。`
	if inTerm {
		run = `执行命令，拿到输出和退出码。用户设置了在他开着的终端里执行，每条命令和输出他都看着，
  所以一次一条、写得让人看得懂，别把一大堆不相干的命令串在一起；输出很长的先筛一下。
  终端用不了时会自动改在后台执行，结果里会说明。它有终端，会等人确认的命令要加 -y 之类的参数；
  有的程序按终端宽度截断输出，比如 ps 要加 ww。`
		show = `往用户的终端里直接打字。平时用不到，run 已经在那里执行了，不用再演示一遍；
  只在要回答终端里程序的提问、退出全屏程序时用。`
	}
	return agentDocBegin + `
# 服务器：` + h.Name + `

这个文件夹专门用来管理一台服务器：` + "`" + h.User + "@" + net.JoinHostPort(h.Host, fmt.Sprint(h.Port)) + "`" + `。
这是 kshell 连它用的地址；要是写着 127.0.0.1，说的是 kshell 所在的那台机器。
用户说的“服务器”“终端”“这台机器”都是指它。你自己跑在另一台机器（kshell 所在的机器）上，
对服务器的一切操作都要经过名为 kshell 的 MCP 工具：

- ` + "`run`" + `：` + run + `
- ` + "`terminal_type`" + `：` + show + `
- ` + "`terminal_read`" + `：看用户终端里现在有什么。打字之前先看一眼：前台有程序在跑、或者用户正打到
  一半时，不要往里打字。
- ` + "`upload` / `download`" + `：在这个文件夹和服务器之间传文件。

脚本、配置这类配套文件放在这个文件夹里，要用时上传。自带的文件工具只能动本机的文件，
动不了服务器上的。会丢数据、断网、重启服务器的操作，先问用户。

你只管这一台。不要从它登录别的服务器，也不要为了连别的机器去动 SSH 密钥、known_hosts；
要别的机器配合时，说清楚需要对方做什么。临时起的进程、临时文件，用完清掉。
结论只写真正看到的：没测到就说没测到，推测要标明是推测。
` + agentDocEnd
}

// 自带的 bash / eval 跑在 kshell 这台机器上，容易把给服务器的命令执行到这里来，默认关掉。
const agentConfig = `# 自带的 bash / eval 在 kshell 所在的机器上执行，不在服务器上，所以关着。
# 要在本机编译、跑脚本时可以自己改成 true；kshell 不会再改这个文件。
bash:
  enabled: false
eval:
  py: false
  js: false
`

// prepareAgent 建好文件夹，并把其中由 kshell 管的内容更新到最新。
func (s *Server) prepareAgent(h *Host) (string, error) {
	dir, err := s.agentDir(h)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	p, err := s.prefs()
	if err != nil {
		return "", err
	}
	docPath := filepath.Join(dir, "AGENTS.md")
	old, err := os.ReadFile(docPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	doc := agentDoc(*h, p.AgentTerminal) + "\n"
	if len(old) > 0 {
		doc += "\n" + string(old)
	}
	if head, rest, ok := strings.Cut(string(old), agentDocBegin); ok {
		if _, tail, ok := strings.Cut(rest, agentDocEnd); ok {
			doc = head + agentDoc(*h, p.AgentTerminal) + tail
		}
	}
	if doc != string(old) {
		if err := os.WriteFile(docPath, []byte(doc), 0o600); err != nil {
			return "", err
		}
	}

	return dir, s.writeOmpConfig(dir, h.ID)
}

// writeOmpConfig 写好 omp 在 dir 里要用的项目配置。
func (s *Server) writeOmpConfig(dir string, id int64) error {
	if err := os.MkdirAll(filepath.Join(dir, ".omp"), 0o700); err != nil {
		return err
	}
	mcpPath := filepath.Join(dir, ".omp", "mcp.json")
	conf := map[string]any{}
	if b, err := os.ReadFile(mcpPath); err == nil {
		if err := json.Unmarshal(b, &conf); err != nil {
			return fmt.Errorf("%s 不是有效的 JSON：%v", mcpPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	servers, _ := conf["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
		conf["mcpServers"] = servers
	}
	servers["kshell"] = map[string]any{
		"type":    "http",
		"url":     fmt.Sprintf("http://%s/mcp/%d", s.localAddr(), id),
		"headers": map[string]string{"Authorization": "Bearer " + s.agentToken(id)},
		"timeout": (agentRunMax + time.Minute).Milliseconds(),
	}
	b, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(mcpPath, append(b, '\n'), 0o600); err != nil {
		return err
	}

	f, err := os.OpenFile(filepath.Join(dir, ".omp", "config.yml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(agentConfig)
	return errors.Join(err, f.Close())
}

// localAddr 是本机访问 kshell 用的地址。
func (s *Server) localAddr() string {
	host, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		return s.addr
	}
	if ip, err := netip.ParseAddr(host); host == "" || err == nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func (s *Server) agentToken(hostID int64) string {
	return s.st.box.token(fmt.Sprintf("agent:%d", hostID))
}

// agentStart 打开一个对话：已经开着就用开着的，convo 是空的就新建一个。
func (s *Server) agentStart(hostID int64, convo string, rows, cols int) (*termSession, error) {
	s.agentMu.Lock()
	defer s.agentMu.Unlock()
	if convo == "" {
		convo = newUUID()
	} else if !uuidRe.MatchString(convo) {
		return nil, errors.New("对话编号不对")
	} else if ts := s.liveConvo(hostID, convo); ts != nil {
		return ts, nil
	} else if _, saved := s.savedConvo(hostID, convo); saved && s.heldElsewhere([]string{convo}, true)[convo] {
		return nil, errors.New("这个对话正被别处的 omp 使用，不能同时打开")
	}
	omp, err := findOmp()
	if err != nil {
		return nil, err
	}
	h, err := s.st.Host(hostID)
	if err != nil {
		return nil, err
	}
	if !h.Agent {
		return nil, errors.New("这台服务器没有开启绑定 Agent")
	}
	dir, err := s.prepareAgent(&h)
	if err != nil {
		return nil, fmt.Errorf("准备 Agent 文件夹失败：%w", err)
	}
	link := filepath.Join(s.dataDir, "omp-link.ts")
	if err := os.WriteFile(link, ompLink, 0o600); err != nil {
		return nil, err
	}
	inst := newUUID()
	cmd := exec.Command(omp, "--session-id", convo, "-e", link)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PWD="+dir, "TERM=xterm-256color", "COLORTERM=truecolor",
		fmt.Sprintf("KSHELL_LINK=http://%s/agentlink/%d", s.localAddr(), hostID), "KSHELL_TOKEN="+s.agentToken(hostID), "KSHELL_OMP="+inst)
	if os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" {
		cmd.Env = append(cmd.Env, "LANG=C.UTF-8")
	}
	p, err := startLocal(cmd, rows, cols)
	if err != nil {
		return nil, fmt.Errorf("启动 omp 失败：%w", err)
	}
	ts := &termSession{hostID: hostID, agent: true, inst: inst, convo: convo, dir: dir, sess: p, stdin: p.pty, rows: rows, cols: cols}
	if err := s.termRun(ts, p.pty, p.wait, func() { p.pty.Close() }); err != nil {
		p.Close()
		return nil, err
	}
	log.Printf("服务器 %d 打开 omp（%s）", hostID, dir)
	return ts, nil
}

// agentStop 结束文件夹里所有的 omp 并等它们退出，好让对话存完。
func (s *Server) agentStop(hostID int64, why string) {
	for _, ts := range s.agentSessions(hostID) {
		ts.kill(why)
	}
	for i := 0; i < 80 && len(s.agentSessions(hostID)) > 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
}

// agentTerminal 接到一个对话上：session 是断线重连时原来的会话号，convo 是对话编号，都没有就新建对话。
func (s *Server) agentTerminal(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	convo := r.URL.Query().Get("convo")
	var ts *termSession
	for _, x := range s.agentSessions(id) {
		if x.id == r.URL.Query().Get("session") {
			ts = x
		}
	}
	if ts == nil && convo != "" {
		ts = s.liveConvo(id, convo)
	}
	s.serveTerm(w, r, id, ts, func(id int64, rows, cols int) (*termSession, error) {
		return s.agentStart(id, convo, rows, cols)
	})
}

func (s *Server) agentSettingsGet(w http.ResponseWriter, r *http.Request) {
	root, err := s.agentRoot()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, agentSettings{Root: root})
}

func cleanAgentRoot(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return defaultAgentRoot(), nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = home + p[1:]
	}
	if !filepath.IsAbs(p) || strings.ContainsFunc(p, unicode.IsControl) {
		return "", errors.New("母目录要填绝对路径，比如 /root/kshell-agents")
	}
	if p = filepath.Clean(p); p == "/" {
		return "", errors.New("母目录不能是 /")
	}
	return p, nil
}

// agentSettingsPut 换母目录：已有的文件夹连同 omp 的对话一起搬过去，有一个搬不动就全部搬回来。
func (s *Server) agentSettingsPut(w http.ResponseWriter, r *http.Request) {
	var body agentSettings
	if !decodeBody(w, r, &body) {
		return
	}
	bad := func(err error) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error()) }
	root, err := cleanAgentRoot(body.Root)
	if err != nil {
		bad(err)
		return
	}
	s.agentMu.Lock()
	defer s.agentMu.Unlock()
	old, err := s.agentRoot()
	if err != nil {
		s.fail(w, err)
		return
	}
	moved := 0
	if root != old {
		if moved, err = s.moveAgents(old, root); err != nil {
			bad(err)
			return
		}
	}
	if err := s.st.Set("agent", agentSettings{Root: root}); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"root": root, "moved": moved})
}

func (s *Server) moveAgents(old, root string) (int, error) {
	hosts, err := s.st.Hosts()
	if err != nil {
		return 0, err
	}
	type move struct{ from, to string }
	var todo []move
	var running []int64
	for _, h := range hosts {
		if h.AgentDir == "" {
			continue
		}
		m := move{filepath.Join(old, h.AgentDir), filepath.Join(root, h.AgentDir)}
		if root == m.from || strings.HasPrefix(root, m.from+"/") {
			return 0, fmt.Errorf("母目录不能放在“%s”的文件夹里面", h.Name)
		}
		if _, err := os.Lstat(m.from); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return 0, err
		}
		if _, err := os.Lstat(m.to); err == nil {
			return 0, fmt.Errorf("%s 已经存在，搬不过去", m.to)
		}
		todo = append(todo, m)
		running = append(running, h.ID)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return 0, fmt.Errorf("建不了母目录：%w", err)
	}
	if len(todo) == 0 {
		return 0, moveRootDoc(old, root)
	}
	for _, id := range running {
		s.agentStop(id, "母目录换了位置")
	}
	mv := func(m move) error { return s.ompMove(m.from, m.to) }
	for i, m := range todo {
		if err := mv(m); err != nil {
			for _, d := range todo[:i] {
				if e := mv(move{d.to, d.from}); e != nil {
					err = errors.Join(err, e)
				}
			}
			return 0, err
		}
		log.Printf("agent 文件夹 %s 搬到 %s", m.from, m.to)
	}
	return len(todo), moveRootDoc(old, root)
}

// moveRootDoc 把用户放在母目录里、对所有服务器生效的 AGENTS.md 带到新的母目录。
func moveRootDoc(old, root string) error {
	from, to := filepath.Join(old, "AGENTS.md"), filepath.Join(root, "AGENTS.md")
	b, err := os.ReadFile(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := os.Lstat(to); err == nil {
		return nil
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		return err
	}
	return os.Remove(from)
}
