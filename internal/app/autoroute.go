package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// 傻瓜跳板：连服务器时在本地把域名解析成 IP，用选定的 IP 库查它在哪个国家 / 大洲，按规则
// 决定直出还是走某个代理。国家的规则优先于大洲的，都没有就走默认。
//
// 地区结果按 IP 缓存在 geo 表里：ip.sb 限流很严，反复重连时不能每次都去问。

const (
	geoTTL     = 7 * 24 * time.Hour
	geoTimeout = 6 * time.Second
)

// geoSources 是可选的 IP 库，值是查询地址，%s 处填 IP。
var geoSources = map[string]string{
	geoIPSB:      "https://api.ip.sb/geoip/%s",
	geoCountryIs: "https://api.country.is/%s?fields=continent",
}

const (
	geoIPSB      = "ip.sb"
	geoCountryIs = "country.is"
)

const geoSchema = `
CREATE TABLE IF NOT EXISTS geo (ip TEXT PRIMARY KEY, country TEXT NOT NULL, continent TEXT NOT NULL, ts INTEGER NOT NULL);
`

type routeRule struct {
	Kind    string `json:"kind"` // country / continent
	Code    string `json:"code"`
	ProxyID int64  `json:"proxy_id"` // 0 = 直出
}

type AutoRoute struct {
	Enabled bool        `json:"enabled"`
	Source  string      `json:"source"`        // geoSources 里的一个
	Default int64       `json:"default_proxy"` // 0 = 直出
	Rules   []routeRule `json:"rules"`
}

// routeChoice 是给一个地址选好的路。
type routeChoice struct {
	IP        string `json:"ip"`
	Country   string `json:"country"`
	Continent string `json:"continent"`
	Match     string `json:"match"` // country / continent / default / private
	Note      string `json:"note"`  // 为什么没查到地区
	ProxyName string `json:"proxy"` // 空 = 直出

	proxy *Proxy
}

func (s *Server) autoRoute() (AutoRoute, error) {
	a := AutoRoute{Source: geoIPSB, Rules: []routeRule{}}
	_, err := s.st.Get("autoroute", &a)
	return a, err
}

var (
	cgnat  = netip.MustParsePrefix("100.64.0.0/10")
	fakeIP = netip.MustParsePrefix("198.18.0.0/15") // Clash 等软件的假 IP，看不出真实地区
)

func isPrivate(ip netip.Addr) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || cgnat.Contains(ip)
}

// resolveHost 在本地解析 host，有 IPv4 就用 IPv4。
func resolveHost(ctx context.Context, host string) (netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap(), nil
	}
	ctx, cancel := context.WithTimeout(ctx, geoTimeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return netip.Addr{}, fmt.Errorf("本地解析不了 %s", host)
	}
	for _, ip := range ips {
		if ip.Unmap().Is4() {
			return ip.Unmap(), nil
		}
	}
	return ips[0], nil
}

// lookupGeo 返回 IP 的国家和大洲代码；问不到时宁可用过期的缓存。
func (s *Server) lookupGeo(ctx context.Context, source, ip string) (country, continent string, err error) {
	var ts int64
	cached := s.st.db.QueryRow(`SELECT country, continent, ts FROM geo WHERE ip = ?`, ip).Scan(&country, &continent, &ts) == nil
	if cached && time.Since(time.Unix(ts, 0)) < geoTTL {
		return country, continent, nil
	}
	c, k, err := askGeo(ctx, source, ip)
	if err != nil {
		if cached {
			return country, continent, nil
		}
		return "", "", err
	}
	if _, err := s.st.db.Exec(`INSERT OR REPLACE INTO geo (ip, country, continent, ts) VALUES (?, ?, ?, ?)`, ip, c, k, time.Now().Unix()); err != nil {
		log.Printf("记录 IP 地区失败: %v", err)
	}
	return c, k, nil
}

func askGeo(ctx context.Context, source, ip string) (country, continent string, err error) {
	ctx, cancel := context.WithTimeout(ctx, geoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf(geoSources[source], ip), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "kshell")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("连不上 %s", source)
	}
	defer resp.Body.Close()
	// 前两个是 ip.sb 的字段，后两个是 country.is 的
	var body struct {
		CountryCode   string          `json:"country_code"`
		ContinentCode string          `json:"continent_code"`
		Country       string          `json:"country"`
		Continent     string          `json:"continent"`
		Error         json.RawMessage `json:"error"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body)
	country, continent = body.CountryCode, body.ContinentCode
	if source == geoCountryIs {
		country, continent = body.Country, body.Continent
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || strings.Contains(string(body.Error), "rate_limit"):
		return "", "", fmt.Errorf("%s 查询太频繁，被限流了", source)
	case resp.StatusCode == http.StatusNotFound:
		return "", "", fmt.Errorf("%s 不知道这个 IP 在哪", source)
	case resp.StatusCode != http.StatusOK:
		return "", "", fmt.Errorf("%s 回答 %s", source, resp.Status)
	case err != nil:
		return "", "", fmt.Errorf("看不懂 %s 的回答", source)
	case country == "" && continent == "":
		return "", "", fmt.Errorf("%s 不知道这个 IP 在哪", source)
	}
	return country, continent, nil
}

// chooseRoute 按规则给 host 选路。查不到地区不算错，走默认。
func (s *Server) chooseRoute(ctx context.Context, a AutoRoute, host string) (routeChoice, error) {
	c := routeChoice{Match: "default"}
	id := a.Default
	ip, err := resolveHost(ctx, host)
	switch {
	case err != nil:
		c.Note = err.Error()
	case isPrivate(ip):
		c.IP, c.Match = ip.String(), "private"
		return c, nil
	case fakeIP.Contains(ip):
		c.Note = "本地解析到的是代理软件的假 IP（" + ip.String() + "），看不出地区"
	default:
		c.IP = ip.String()
		if c.Country, c.Continent, err = s.lookupGeo(ctx, a.Source, c.IP); err != nil {
			c.Note = err.Error()
			break
		}
		for _, r := range a.Rules {
			if r.Kind == "country" && r.Code == c.Country {
				c.Match, id = r.Kind, r.ProxyID
				break
			}
			if r.Kind == "continent" && r.Code == c.Continent && c.Match == "default" {
				c.Match, id = r.Kind, r.ProxyID
			}
		}
	}
	if id == 0 {
		return c, nil
	}
	p, err := s.st.Proxy(id)
	if err != nil {
		return c, fatalError{fmt.Errorf("傻瓜跳板：%w", err)}
	}
	c.proxy, c.ProxyName = &p, p.Name
	return c, nil
}

func (s *Server) autoRouteGet(w http.ResponseWriter, r *http.Request) {
	a, err := s.autoRoute()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, a)
}

var (
	countryCode    = regexp.MustCompile(`^[A-Z]{2}$`)
	continentCodes = map[string]bool{"AF": true, "AN": true, "AS": true, "EU": true, "NA": true, "OC": true, "SA": true}
)

func (s *Server) autoRoutePut(w http.ResponseWriter, r *http.Request) {
	old, err := s.autoRoute()
	if err != nil {
		s.fail(w, err)
		return
	}
	a := AutoRoute{Source: old.Source, Rules: []routeRule{}}
	if !decodeBody(w, r, &a) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "BAD_REQUEST", msg) }
	if geoSources[a.Source] == "" {
		bad("没有这个 IP 库")
		return
	}
	seen := map[string]bool{}
	ids := []int64{a.Default}
	for _, x := range a.Rules {
		if !(x.Kind == "country" && countryCode.MatchString(x.Code)) && !(x.Kind == "continent" && continentCodes[x.Code]) {
			bad("有一条规则的国家 / 大洲不对")
			return
		}
		if seen[x.Kind+x.Code] {
			bad("同一个国家 / 大洲只能有一条规则")
			return
		}
		seen[x.Kind+x.Code] = true
		ids = append(ids, x.ProxyID)
	}
	for _, id := range ids {
		if id != 0 {
			if _, err := s.st.Proxy(id); err != nil {
				bad(err.Error())
				return
			}
		}
	}
	if err := s.st.Set("autoroute", a); err != nil {
		s.fail(w, err)
		return
	}
	if a.Source != old.Source {
		if _, err := s.st.db.Exec(`DELETE FROM geo`); err != nil {
			s.fail(w, err)
			return
		}
	}
	writeJSON(w, a)
}

// autoRouteTest 只选路，不连接。
func (s *Server) autoRouteTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Host string `json:"host"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	host := strings.Trim(strings.TrimSpace(body.Host), "[]")
	if host == "" || strings.ContainsAny(host, " \t\r\n/@") {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "填 IP 或域名")
		return
	}
	a, err := s.autoRoute()
	if err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.chooseRoute(r.Context(), a, host)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	writeJSON(w, c)
}
