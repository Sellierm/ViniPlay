package app

import (
	"net"
	"net/http"
	"strconv"
	"strings"
)

// trustProxy reproduces Express' "trust proxy" setting (proxy-addr semantics).
type trustProxy struct {
	all   bool
	hops  int // >0: trust this many hops from the socket
	nets  []*net.IPNet
	isSet bool
}

var trustKeywords = map[string][]string{
	"loopback":    {"127.0.0.1/8", "::1/128"},
	"linklocal":   {"169.254.0.0/16", "fe80::/10"},
	"uniquelocal": {"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"},
}

// parseTrustProxy follows server.js: "true"/"false" -> boolean, digits -> hop count, else a list.
func parseTrustProxy(raw string) trustProxy {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return trustProxy{}
	}
	t := trustProxy{isSet: true}
	switch strings.ToLower(raw) {
	case "true":
		t.all = true
		return t
	case "false":
		t.isSet = false
		return t
	}
	if n, err := strconv.Atoi(raw); err == nil {
		t.hops = n
		if n == 0 {
			t.isSet = false
		}
		return t
	}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		cidrs := trustKeywords[strings.ToLower(item)]
		if cidrs == nil {
			cidrs = []string{item}
		}
		for _, c := range cidrs {
			if !strings.Contains(c, "/") {
				if ip := net.ParseIP(c); ip != nil && ip.To4() != nil {
					c += "/32"
				} else {
					c += "/128"
				}
			}
			if _, n, err := net.ParseCIDR(c); err == nil {
				t.nets = append(t.nets, n)
			}
		}
	}
	return t
}

func (t trustProxy) trusts(addr string, hop int) bool {
	if t.all {
		return true
	}
	if t.hops > 0 {
		return hop < t.hops
	}
	ip := net.ParseIP(strings.TrimPrefix(addr, "::ffff:"))
	if ip == nil {
		return false
	}
	for _, n := range t.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// socketAddr returns the peer IP of the TCP connection (no port).
func socketAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// reqIP mirrors Express req.ip.
func (t trustProxy) reqIP(r *http.Request) string {
	addrs := []string{socketAddr(r)}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			addrs = append(addrs, strings.TrimSpace(parts[i]))
		}
	}
	for i := 0; i < len(addrs)-1; i++ {
		if !t.trusts(addrs[i], i) {
			return addrs[i]
		}
	}
	return addrs[len(addrs)-1]
}

// reqSecure mirrors Express req.secure.
func (t trustProxy) reqSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !t.trusts(socketAddr(r), 0) {
		return false
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	return strings.TrimSpace(proto) == "https"
}

// rawClientIP mirrors `req.clientIp = req.headers['x-forwarded-for'] || req.socket.remoteAddress`.
func rawClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return xff
	}
	return socketAddr(r)
}
