package app

import (
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// /api/image-proxy fetches any URL a signed-in user gives it. Public addresses are fine; private ones
// would let that user reach the server's own network, so they are limited to what an admin set up.

var errPrivateAddress = errors.New("address is not public")

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, also Tailscale
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64: embeds any IPv4 address
}

func isPublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// publicOnlyHTTP checks the address after DNS resolution, on every connection: a public name that
// resolves or redirects to a private address is refused too.
var publicOnlyHTTP = &http.Transport{
	DialContext: (&net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !isPublicAddr(ap.Addr()) {
			return errPrivateAddress
		}
		return nil
	}}).DialContext,
	TLSHandshakeTimeout: 10 * time.Second,
	MaxIdleConnsPerHost: 4,
	IdleConnTimeout:     90 * time.Second,
}

// isConfiguredImage tells whether an image comes from what an admin set up: the host of a source, or
// the exact logo URL of a channel.
func (a *App) isConfiguredImage(u *url.URL) bool {
	settings := a.getSettings()
	for _, key := range []string{"m3uSources", "epgSources"} {
		for _, s := range sourceList(settings, key) {
			server, _, _, _, _ := xcCredentials(s)
			for _, raw := range []string{strOrEmpty(s.Get("path")), server} {
				if su, err := url.Parse(raw); err == nil && su.Host != "" && hostPort(su) == hostPort(u) {
					return true
				}
			}
		}
	}
	row, err := a.db.Get("SELECT 1 AS found FROM channel_logos WHERE source_url = ? OR epg_icon_url = ? LIMIT 1", u.String(), u.String())
	if err != nil {
		log.Printf("[IMAGE_PROXY] Could not look up a channel logo: %v", err)
	}
	return row != nil
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// setImageType sets the headers of a proxied image. An SVG can carry scripts, which run when it is
// opened as a page: as an attachment it still shows in <img> but is downloaded when opened.
func setImageType(h http.Header, mime string) {
	h.Set("Content-Type", mime)
	h.Set("X-Content-Type-Options", "nosniff")
	if strings.Contains(strings.ToLower(mime), "svg") {
		h.Set("Content-Disposition", `attachment; filename="image.svg"`)
	}
}
