package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
)

// 服务器密码、私钥和私钥密码用 AES-256-GCM 加密后才进数据库，密钥在数据目录的
// secret.key（600）。只拿到数据库文件解不开；备份时两个文件都要带上。

const secretCheckText = "kshell"

type secretBox struct {
	aead cipher.AEAD
	key  []byte
}

// token 算出一个用途固定的访问令牌，不用存；没有密钥文件猜不出来。
func (b *secretBox) token(purpose string) string {
	m := hmac.New(sha256.New, b.key)
	m.Write([]byte("token:" + purpose))
	return hex.EncodeToString(m.Sum(nil))
}

func openSecretBox(path string, st *Store) (*secretBox, error) {
	var check []byte
	have, err := st.Get("secret_check", &check)
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if have {
			return nil, fmt.Errorf("数据库里有加密过的密码，但找不到密钥文件 %s，把它从备份里放回来", path)
		}
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		err = os.WriteFile(path, key, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("密钥文件 %s 坏了：应该是 32 字节，现在是 %d", path, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	b := &secretBox{aead: aead, key: key}
	if have {
		if got, err := b.open("check", check); err != nil || got != secretCheckText {
			return nil, fmt.Errorf("密钥文件 %s 和数据库对不上，换回原来的那个", path)
		}
		return b, nil
	}
	check, err = b.seal("check", secretCheckText)
	if err != nil {
		return nil, err
	}
	return b, st.Set("secret_check", check)
}

// seal 加密 text；purpose 绑进密文，一种用途的密文换到别处解不开。空串存成 nil。
func (b *secretBox) seal(purpose, text string) ([]byte, error) {
	if text == "" {
		return nil, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, []byte(text), []byte(purpose)), nil
}

func (b *secretBox) open(purpose string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	n := b.aead.NonceSize()
	if len(data) < n {
		return "", errors.New("加密数据不完整")
	}
	out, err := b.aead.Open(nil, data[:n], data[n:], []byte(purpose))
	if err != nil {
		return "", errors.New("解密失败：密钥文件和数据库对不上")
	}
	return string(out), nil
}
