package app

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// proxyTrust 是 -trust-proxy 的设置：除了本机，还相信哪些反向代理报来的访问来源。
type proxyTrust struct {
	nets       []netip.Prefix
	cloudflare bool
}

// trusted 启动时设好，之后只读。
var trusted proxyTrust

// cloudflareNets 来自 https://www.cloudflare.com/ips/
var cloudflareNets = prefixes(`
173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18
108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22 198.41.128.0/17
162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22
2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32 2a06:98c0::/29 2c0f:f248::/32`)

func prefixes(s string) []netip.Prefix {
	var out []netip.Prefix
	for _, x := range strings.Fields(s) {
		out = append(out, netip.MustParsePrefix(x))
	}
	return out
}

func parseProxyTrust(s string) (proxyTrust, error) {
	var t proxyTrust
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if x == "cloudflare" {
			t.cloudflare = true
			continue
		}
		n, err := network(x)
		if err != nil || n.Bits() == 0 {
			return t, fmt.Errorf("-trust-proxy 里的 %q 不对，要写 IP、网段或 cloudflare", x)
		}
		t.nets = append(t.nets, n.Masked())
	}
	return t, nil
}

func inNets(nets []netip.Prefix, ip netip.Addr) bool {
	return slices.ContainsFunc(nets, func(n netip.Prefix) bool { return n.Contains(ip) })
}
