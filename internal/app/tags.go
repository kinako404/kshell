package app

import (
	"database/sql/driver"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"
)

// 服务器的标签，库里用空格隔开存成一列，前面的 # 只在界面上显示。

const (
	maxTags   = 12
	maxTagLen = 20
)

type tagList []string

func (t *tagList) Scan(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("标签的类型不对：%T", v)
	}
	*t = append(tagList{}, strings.Fields(s)...)
	return nil
}

func (t tagList) Value() (driver.Value, error) { return strings.Join(t, " "), nil }

// clean 去掉 #、空白和重复的（不分大小写），太长、太多的截掉。
func (t tagList) clean() tagList {
	out := tagList{}
	for _, tag := range strings.FieldsFunc(strings.Join(t, " "), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("#＃,，、", r)
	}) {
		tag = truncRunes(tag, maxTagLen)
		if len(out) < maxTags && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, tag) }) {
			out = append(out, tag)
		}
	}
	return out
}

// tagHost 只换标签，不影响开着的连接。
func (s *Server) tagHost(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Tags tagList `json:"tags"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if _, err := s.st.Host(id); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		return
	}
	tags := body.Tags.clean()
	if _, err := s.st.db.Exec(`UPDATE hosts SET tags = ? WHERE id = ?`, tags, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"tags": tags})
}
