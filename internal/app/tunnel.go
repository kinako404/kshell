package app

import (
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"kshell/internal/link"
)

// 组网客户端：装在别的机器上的 kshell-client 经 GET /tunnel（WebSocket）连进来，之后能当
// 端口转发的入口或出口（forwards.go）。令牌只在添加时看得到，库里存哈希。

const clientsSchema = `
CREATE TABLE IF NOT EXISTS clients (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL, hash TEXT NOT NULL UNIQUE, created INTEGER NOT NULL, last_seen INTEGER NOT NULL DEFAULT 0
);
`

type linkClient struct {
	ID       int64      `json:"id"`
	Name     string     `json:"name"`
	Created  int64      `json:"created"`
	LastSeen int64      `json:"last_seen"`
	Online   bool       `json:"online"`
	IP       string     `json:"ip"`
	Info     *link.Info `json:"info"`
}

type liveClient struct {
	peer *link.Peer
	ip   string
	info link.Info
}

type tunnelManager struct {
	mu    sync.Mutex
	live  map[int64]*liveClient
	wake  chan struct{} // 有客户端上线、下线时关掉换新的
	hands chan struct{} // 同时在握手的，防止没令牌的占满
}

func newTunnelManager() *tunnelManager {
	return &tunnelManager{live: map[int64]*liveClient{}, wake: make(chan struct{}), hands: make(chan struct{}, 32)}
}

func (t *tunnelManager) changed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.wake
}

// set 换掉一个客户端的连接，返回原来的；c 是 nil 就是下线。
func (t *tunnelManager) set(id int64, c *liveClient) *liveClient {
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.live[id]
	if c == nil {
		delete(t.live, id)
	} else {
		t.live[id] = c
	}
	close(t.wake)
	t.wake = make(chan struct{})
	return old
}

func (t *tunnelManager) peer(id int64) (*link.Peer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c := t.live[id]; c != nil {
		return c.peer, nil
	}
	return nil, link.ErrOffline
}

func (t *tunnelManager) kick(id int64, why string) {
	if old := t.set(id, nil); old != nil {
		old.peer.Close(why)
	}
}

func (t *tunnelManager) lockdown() {
	t.mu.Lock()
	var ids []int64
	for id := range t.live {
		ids = append(ids, id)
	}
	t.mu.Unlock()
	for _, id := range ids {
		go t.kick(id, "面板已紧急锁定")
	}
}

// tunnelKey 是面板在隧道里的身份，从密钥文件算出来，换了密钥文件旧令牌就作废。
func (s *Server) tunnelKey() (ssh.Signer, error) {
	seed, err := hex.DecodeString(s.st.box.token("tunnel"))
	if err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
}

func clientHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *Server) tunnel(w http.ResponseWriter, r *http.Request) {
	t := s.tun
	select {
	case t.hands <- struct{}{}:
	default:
		writeError(w, http.StatusServiceUnavailable, "BUSY", "正在连接的客户端太多")
		return
	}
	id, c := s.tunnelOpen(w, r)
	<-t.hands
	if c == nil {
		return
	}
	defer func() {
		t.mu.Lock()
		mine := t.live[id] == c
		t.mu.Unlock()
		if mine {
			t.set(id, nil)
		}
		s.clientSeen(id)
		log.Printf("客户端 %d 断开", id)
	}()
	if old := t.set(id, c); old != nil {
		go old.peer.Close("同一个令牌在另一处连上来了，一个令牌只能给一台机器用")
	}
	// 登记之后再查一遍：握手期间可能刚锁定或者刚删掉
	var there bool
	cfg, err := loginSettings(s.st.db)
	if err == nil {
		err = s.st.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM clients WHERE id = ?)`, id).Scan(&there)
	}
	if err != nil || cfg.Locked || !there {
		c.peer.Close("面板已锁定，或者这个客户端已经删除")
		return
	}
	s.clientSeen(id)
	log.Printf("客户端 %d 连上，来自 %s（%q，%q）", id, c.ip, c.info.Host, c.info.OS)
	select {
	case <-c.peer.Done():
	case <-s.ctx.Done():
		c.peer.Close("")
	}
}

func (s *Server) tunnelOpen(w http.ResponseWriter, r *http.Request) (int64, *liveClient) {
	key, err := s.tunnelKey()
	if err != nil {
		s.fail(w, err)
		return 0, nil
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return 0, nil
	}
	ws.SetReadLimit(-1)
	nc := websocket.NetConn(s.ctx, ws, websocket.MessageBinary)
	peer, id, info, err := link.Accept(nc, ws.CloseNow, key, func(secret string) (id int64, err error) {
		err = s.st.db.QueryRow(`SELECT id FROM clients WHERE hash = ?`, clientHash(secret)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			err = errors.New("令牌不对")
		}
		return id, err
	})
	if err != nil {
		return 0, nil
	}
	info.Host, info.OS, info.Version = truncRunes(info.Host, 100), truncRunes(info.OS, 40), truncRunes(info.Version, 40)
	return id, &liveClient{peer: peer, ip: requestSource(r).IP, info: info}
}

func (s *Server) clientSeen(id int64) {
	if _, err := s.st.db.Exec(`UPDATE clients SET last_seen = ? WHERE id = ?`, time.Now().Unix(), id); err != nil {
		log.Printf("记录客户端时间失败: %v", err)
	}
}

func (s *Store) clientExists(id int64) error {
	var ok bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM clients WHERE id = ?)`, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("没有这个客户端")
	}
	return nil
}

func (s *Server) clients() ([]linkClient, error) {
	rs, err := s.st.db.Query(`SELECT id, name, created, last_seen FROM clients ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []linkClient{}
	s.tun.mu.Lock()
	defer s.tun.mu.Unlock()
	for rs.Next() {
		var c linkClient
		if err := rs.Scan(&c.ID, &c.Name, &c.Created, &c.LastSeen); err != nil {
			return nil, err
		}
		if l := s.tun.live[c.ID]; l != nil {
			c.Online, c.IP, c.Info = true, l.ip, &l.info
		}
		out = append(out, c)
	}
	return out, rs.Err()
}

func (s *Server) addClient(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	name := truncRunes(strings.TrimSpace(body.Name), 60)
	if name == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "给客户端起个名字")
		return
	}
	key, err := s.tunnelKey()
	if err != nil {
		s.fail(w, err)
		return
	}
	token, err := link.NewToken(key.PublicKey())
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.st.db.Exec(`INSERT INTO clients (name, hash, created) VALUES (?,?,?)`, name, clientHash(token.Secret), time.Now().Unix()); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]string{"token": token.String()})
}

func (s *Server) deleteClient(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.removeForwardsOf(clientNode(id)); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.st.db.Exec(`DELETE FROM clients WHERE id = ?`, id); err != nil {
		s.fail(w, err)
		return
	}
	s.tun.kick(id, "这个客户端已经在面板里删除")
	log.Printf("删除客户端 %d", id)
	writeJSON(w, map[string]bool{"ok": true})
}
