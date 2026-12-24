package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSH 私钥。内容和它的密码加密存放，接口只给公钥和指纹。

type Key struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Public        string `json:"public"`
	Fingerprint   string `json:"fingerprint"`
	HasPassphrase bool   `json:"has_passphrase"`
	Created       int64  `json:"created"`

	content, passphrase string
}

const keyCols = `id, name, content, passphrase, public, fingerprint, created`

func (s *Store) scanKey(sc interface{ Scan(...any) error }) (Key, error) {
	var k Key
	var content, pass []byte
	if err := sc.Scan(&k.ID, &k.Name, &content, &pass, &k.Public, &k.Fingerprint, &k.Created); err != nil {
		return k, err
	}
	k.HasPassphrase = len(pass) > 0
	var err error
	if k.content, err = s.box.open("key.content", content); err != nil {
		return k, err
	}
	k.passphrase, err = s.box.open("key.passphrase", pass)
	return k, err
}

func (s *Store) Keys() ([]Key, error) {
	rs, err := s.db.Query(`SELECT ` + keyCols + ` FROM keys ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Key{}
	for rs.Next() {
		k, err := s.scanKey(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rs.Err()
}

func (s *Store) Key(id int64) (Key, error) {
	k, err := s.scanKey(s.db.QueryRow(`SELECT `+keyCols+` FROM keys WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return k, errors.New("密钥不存在")
	}
	return k, err
}

func (k Key) signer() (ssh.Signer, error) {
	if k.passphrase != "" {
		sg, err := ssh.ParsePrivateKeyWithPassphrase([]byte(k.content), []byte(k.passphrase))
		if err != nil {
			return nil, fmt.Errorf("私钥解不开（密码不对？）：%v", err)
		}
		return sg, nil
	}
	sg, err := ssh.ParsePrivateKey([]byte(k.content))
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		return nil, errors.New("这把私钥有密码，要一起填上")
	}
	if err != nil {
		return nil, fmt.Errorf("读不出私钥：%v", err)
	}
	return sg, nil
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.st.Keys()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"keys": keys})
}

// addKey 导入一把私钥，或者（generate）生成一把新的 ed25519。
func (s *Server) addKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string `json:"name"`
		Content    string `json:"content"`
		Passphrase string `json:"passphrase"`
		Generate   bool   `json:"generate"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	k := Key{Name: truncRunes(strings.TrimSpace(body.Name), 60), passphrase: body.Passphrase, Created: time.Now().Unix()}
	if k.Name == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "给密钥起个名字")
		return
	}
	if body.Generate {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			s.fail(w, err)
			return
		}
		block, err := ssh.MarshalPrivateKey(priv, "kshell")
		if err != nil {
			s.fail(w, err)
			return
		}
		k.content, k.passphrase = string(pem.EncodeToMemory(block)), ""
	} else {
		k.content = strings.TrimSpace(strings.ReplaceAll(body.Content, "\r\n", "\n")) + "\n"
	}
	sg, err := k.signer()
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_KEY", err.Error())
		return
	}
	k.Public = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sg.PublicKey())))
	k.Fingerprint = ssh.FingerprintSHA256(sg.PublicKey())
	k.HasPassphrase = k.passphrase != ""
	content, err := s.st.box.seal("key.content", k.content)
	if err != nil {
		s.fail(w, err)
		return
	}
	pass, err := s.st.box.seal("key.passphrase", k.passphrase)
	if err != nil {
		s.fail(w, err)
		return
	}
	res, err := s.st.db.Exec(`INSERT INTO keys (name, content, passphrase, public, fingerprint, created) VALUES (?,?,?,?,?,?)`,
		k.Name, content, pass, k.Public, k.Fingerprint, k.Created)
	if err != nil {
		s.fail(w, err)
		return
	}
	if k.ID, err = res.LastInsertId(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"key": k})
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	hosts, err := s.st.Hosts()
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, h := range hosts {
		if h.Auth == authKey && h.KeyID == id {
			writeError(w, http.StatusConflict, "IN_USE", fmt.Sprintf("“%s”还在用这把密钥，先改掉那边", h.Name))
			return
		}
	}
	if _, err := s.st.db.Exec(`DELETE FROM keys WHERE id = ?`, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
