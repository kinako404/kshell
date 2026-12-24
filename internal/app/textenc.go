package app

import (
	"bytes"
	"errors"
	"fmt"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// 文本编辑器的编码。网页里一律是 UTF-8，读写文件时在这里转换；没改过的文件存回去
// 必须一个字节都不变。

const (
	encUTF8    = "utf-8"
	encUTF8BOM = "utf-8-bom"
	encGB      = "gb18030" // 包含 GBK 和 GB2312
	encLatin1  = "iso-8859-1"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

var legacyEncodings = map[string]encoding.Encoding{encGB: simplifiedchinese.GB18030, encLatin1: charmap.ISO8859_1}

// detectEncoding 猜文件的编码。GB18030 要求转过去再转回来和原文一样；都不是就按
// iso-8859-1，它每个字节对应一个字符，怎么都能原样存回去。
func detectEncoding(data []byte) string {
	if bytes.HasPrefix(data, utf8BOM) && utf8.Valid(data) {
		return encUTF8BOM
	}
	if utf8.Valid(data) {
		return encUTF8
	}
	if text, err := decodeText(data, encGB); err == nil {
		if back, err := encodeText(text, encGB); err == nil && bytes.Equal(back, data) {
			return encGB
		}
	}
	return encLatin1
}

func decodeText(data []byte, enc string) (string, error) {
	switch enc {
	case encUTF8, encUTF8BOM:
		if !utf8.Valid(data) {
			return "", errors.New("这个文件不是 UTF-8 编码")
		}
		return string(bytes.TrimPrefix(data, utf8BOM)), nil
	}
	e, ok := legacyEncodings[enc]
	if !ok {
		return "", fmt.Errorf("不支持的编码 %q", enc)
	}
	out, err := e.NewDecoder().Bytes(data)
	return string(out), err
}

func encodeText(text, enc string) ([]byte, error) {
	switch enc {
	case "", encUTF8:
		return []byte(text), nil
	case encUTF8BOM:
		return append(bytes.Clone(utf8BOM), text...), nil
	}
	e, ok := legacyEncodings[enc]
	if !ok {
		return nil, fmt.Errorf("不支持的编码 %q", enc)
	}
	out, err := e.NewEncoder().Bytes([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("内容里有 %s 存不了的字符，换成 UTF-8 再保存", enc)
	}
	return out, nil
}
