package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 群发：用户写一段话，原样发给选中的每台服务器的 omp。没开的先开起来，没绑定 agent 的先绑上，
// 没有终端的先开一个终端，让用户看得到 omp 在做什么。
// 消息由 omp 里的扩展 omp-link.ts 来领（linkNext），等 omp 闲下来才送进对话；做完后把最后的
// 回复交回来（linkState）。只在内存里，kshell 重启就没了，对话本身都在。

const (
	batchKeep    = 10              // 留最近几次群发
	batchAtOnce  = 8               // 同时最多让几台干活，一个 omp 要占几百 MB 内存
	batchIdle    = 5 * time.Minute // 为群发开的 omp，做完又没人看就关掉
	batchReply   = 20000
	linkPoll     = 25 * time.Second
	ompStartWait = 2 * time.Minute // 这么久还没联系上，就当 omp 起不来
)

const (
	itemWaiting  = "waiting"  // 排队，前面的还没做完
	itemStarting = "starting" // 等 omp 来领
	itemWorking  = "working"
	itemAsking   = "asking" // 停下来等用户回答，Reply 里是它问的
	itemDone     = "done"
	itemFailed   = "failed"
	itemCanceled = "canceled"
)

type batchItem struct {
	ID    int64  `json:"id"`
	Host  int64  `json:"host"`
	Name  string `json:"name"`
	Convo string `json:"convo"`
	State string `json:"state"`
	Busy  bool   `json:"busy"` // omp 正忙着别的，等它忙完
	Term  string `json:"term"` // 为它新开的终端，网页据此加上标签
	Reply string `json:"reply"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`

	text string
	ts   *termSession
	stop bool // 用户点了停止
	done chan struct{}
}

func (it *batchItem) over() bool {
	return it.State == itemDone || it.State == itemFailed || it.State == itemCanceled
}

type batch struct {
	ID    int64        `json:"id"`
	Text  string       `json:"text"`
	At    int64        `json:"at"`
	Items []*batchItem `json:"items"`
}

type batchManager struct {
	mu    sync.Mutex
	wake  chan struct{} // 有新消息可领、要停止、做完了时关掉换一个
	list  []*batch      // 旧的在前
	last  int64
	slots chan struct{}
}

func newBatchManager() *batchManager {
	return &batchManager{wake: make(chan struct{}), slots: make(chan struct{}, batchAtOnce)}
}

func (m *batchManager) notify() {
	close(m.wake)
	m.wake = make(chan struct{})
}

// find 找第一条符合条件的；调用时要拿着 mu。
func (m *batchManager) find(ok func(*batchItem) bool) *batchItem {
	for _, b := range m.list {
		for _, it := range b.Items {
			if ok(it) {
				return it
			}
		}
	}
	return nil
}

func (m *batchManager) finish(it *batchItem, state, reply string) {
	if it.over() {
		return
	}
	if it.stop {
		state = itemCanceled
	}
	it.State, it.Reply, it.End = state, truncRunes(strings.TrimSpace(reply), batchReply), time.Now().UnixMilli()
	close(it.done)
	m.notify()
	log.Printf("服务器 %d 的群发消息：%s", it.Host, state)
}

func (m *batchManager) fail(it *batchItem, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.finish(it, itemFailed, why)
}

// 锁定后不再接收 omp 回报，让未完成的群发释放并发名额。
func (m *batchManager) lockdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.list {
		for _, it := range b.Items {
			m.finish(it, itemFailed, "紧急锁定，已停止派发和接收结果。已开始的任务可能仍在运行，请核对对话。")
		}
	}
}

// gone 在 omp 退出时调用。
func (m *batchManager) gone(ts *termSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.list {
		for _, it := range b.Items {
			if it.ts == ts {
				m.finish(it, itemFailed, "omp 退出了，没做完")
			}
		}
	}
}

func (s *Server) batchSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs   []int64 `json:"ids"`
		Text  string  `json:"text"`
		Fresh bool    `json:"fresh"` // 新开对话；否则接着最近的那个
	}
	if !decodeBody(w, r, &body) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", msg) }
	text := strings.TrimSpace(strings.ReplaceAll(body.Text, "\r\n", "\n"))
	if text == "" {
		bad("写上要发的消息")
		return
	}
	if _, err := findOmp(); err != nil {
		bad(err.Error())
		return
	}
	all, err := s.st.Hosts()
	if err != nil {
		s.fail(w, err)
		return
	}
	hosts := slices.DeleteFunc(all, func(h Host) bool { return !slices.Contains(body.IDs, h.ID) })
	if len(hosts) == 0 {
		bad("至少选一台服务器")
		return
	}
	bound := []int64{}
	for _, h := range hosts {
		if h.Agent {
			continue
		}
		if _, err := s.st.db.Exec(`UPDATE hosts SET agent = 1 WHERE id = ?`, h.ID); err != nil {
			s.fail(w, err)
			return
		}
		bound = append(bound, h.ID)
	}
	m := s.batches
	m.mu.Lock()
	cfg, err := loginSettings(s.st.db)
	if err != nil || !validSession(s.st.db, cfg, requestSource(r), sessionKey(r)) {
		m.mu.Unlock()
		signedOut(w)
		return
	}
	m.last++
	b := &batch{ID: m.last, Text: text, At: time.Now().UnixMilli()}
	for _, h := range hosts {
		m.last++
		b.Items = append(b.Items, &batchItem{ID: m.last, Host: h.ID, Name: h.Name, State: itemWaiting, text: text, done: make(chan struct{})})
	}
	m.list = append(m.list, b)
	for i := 0; len(m.list) > batchKeep && i < len(m.list); {
		if slices.ContainsFunc(m.list[i].Items, func(it *batchItem) bool { return !it.over() }) {
			i++
		} else {
			m.list = slices.Delete(m.list, i, i+1)
		}
	}
	m.mu.Unlock()
	log.Printf("群发给 %d 台服务器：%s", len(hosts), truncRunes(firstLine(text), 100))
	go func() { // 按顺序占位，排在前面的先做
		for _, it := range b.Items {
			select {
			case m.slots <- struct{}{}:
			case <-it.done:
				continue
			case <-s.ctx.Done():
				return
			}
			go func() {
				defer func() { <-m.slots }()
				s.batchRun(it, body.Fresh)
			}()
		}
	}()
	writeJSON(w, map[string]any{"bound": bound})
}

// batchRun 把 omp 开起来，等它领走消息、做完。
func (s *Server) batchRun(it *batchItem, fresh bool) {
	m := s.batches
	m.mu.Lock()
	if it.over() {
		m.mu.Unlock()
		return
	}
	it.State, it.Start = itemStarting, time.Now().UnixMilli()
	m.mu.Unlock()

	// 开不成也往下走：连不上服务器的话 omp 会说明
	if term, err := s.ensureTerm(it.Host); err != nil {
		log.Printf("给服务器 %d 开终端失败: %v", it.Host, err)
	} else if term != nil {
		m.mu.Lock()
		it.Term = term.id
		m.mu.Unlock()
	}
	cid, opened := newUUID(), true
	if !fresh {
		list, err := s.convosOf(it.Host)
		if err != nil {
			m.fail(it, err.Error())
			return
		}
		if i := slices.IndexFunc(list, func(c convo) bool { return c.State != "held" }); i >= 0 {
			cid, opened = list[i].ID, list[i].Session == ""
		}
	}
	ts, err := s.agentStart(it.Host, cid, 40, 140)
	if err != nil {
		m.fail(it, err.Error())
		return
	}
	if opened {
		ts.batch.Store(true)
	}
	m.mu.Lock()
	it.ts, it.Convo = ts, cid
	m.notify()
	m.mu.Unlock()
	if s.liveConvo(it.Host, cid) == nil {
		m.gone(ts)
	}
	select {
	case <-it.done:
		return
	case <-s.ctx.Done():
		return
	case <-time.After(ompStartWait):
		if !ts.online.Load() {
			m.fail(it, "omp 启动了，但一直没有准备好，打开对话看看")
		}
	}
	select {
	case <-it.done:
	case <-s.ctx.Done():
	}
}

func (s *Server) batchList(w http.ResponseWriter, r *http.Request) {
	m := s.batches
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*batch{}
	for _, b := range slices.Backward(m.list) {
		for _, it := range b.Items {
			it.Busy = it.State == itemStarting && it.ts != nil && it.ts.busy.Load()
		}
		out = append(out, b)
	}
	writeJSON(w, map[string]any{"batches": out})
}

// batchStop 取消一台还没开始的；已经在做的，通知它的 omp 中止。
func (s *Server) batchStop(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	m := s.batches
	m.mu.Lock()
	it := m.find(func(it *batchItem) bool { return it.ID == id })
	if it != nil {
		it.stop = true
		if it.State == itemWorking || it.State == itemAsking {
			m.notify()
		} else {
			m.finish(it, itemCanceled, "")
		}
	}
	m.mu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

// linkNext 让 omp 领下一条消息；带 item 时说明它正在做这一条，等的是停止通知。
func (s *Server) linkNext(w http.ResponseWriter, r *http.Request) {
	ts := s.linkCaller(w, r)
	if ts == nil {
		return
	}
	ts.online.Store(true)
	ctx, cancel := context.WithTimeout(r.Context(), linkPoll)
	defer cancel()
	m := s.batches
	doing, _ := strconv.ParseInt(r.URL.Query().Get("item"), 10, 64)
	for {
		m.mu.Lock()
		wake := m.wake
		if doing != 0 {
			it := m.find(func(it *batchItem) bool { return it.ID == doing && it.ts == ts })
			over, stop := it == nil || it.over(), it != nil && it.stop
			m.mu.Unlock()
			if over {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if stop {
				writeJSON(w, map[string]bool{"stop": true})
				return
			}
			select {
			case <-wake:
				continue
			case <-ctx.Done():
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		it := m.find(func(it *batchItem) bool { return it.ts == ts && it.State == itemStarting })
		if it != nil {
			id, text := it.ID, it.text
			m.mu.Unlock()
			writeJSON(w, map[string]any{"id": id, "text": text})
			return
		}
		m.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
}

// report 记下 omp 对一条消息的回报；返回 false 表示这条已经不用做了。
func (m *batchManager) report(ts *termSession, id int64, state, reply string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(func(it *batchItem) bool { return it.ID == id && it.ts == ts })
	if it == nil || it.over() {
		return false, nil
	}
	switch state {
	case itemWorking, itemAsking:
		it.State, it.Reply = state, truncRunes(reply, batchReply)
	case itemDone, itemFailed:
		m.finish(it, state, reply)
	default:
		return false, errors.New("状态不对")
	}
	return true, nil
}
