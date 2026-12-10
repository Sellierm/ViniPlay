package app

import (
	"crypto/subtle"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type cookieOpts struct {
	secure, partitioned bool
	sameSite            string
}

func (a *App) usesEmbedCookies(secureReq bool) bool {
	return a.cfg.CookieSameSite == "none" && secureReq
}

// baseCookieOptions mirrors src/security.js baseCookieOptions().
func (a *App) baseCookieOptions(secureReq bool) cookieOpts {
	if a.usesEmbedCookies(secureReq) {
		return cookieOpts{secure: true, partitioned: true, sameSite: "none"}
	}
	ss := a.cfg.CookieSameSite
	if ss == "none" {
		ss = "strict"
	}
	return cookieOpts{secure: a.cfg.NodeEnvProd, sameSite: ss}
}

// clearAuthCookies mirrors res.clearCookie for the session and CSRF cookies.
func (a *App) clearAuthCookies(c *Ctx) {
	o := a.baseCookieOptions(c.Secure)
	for _, name := range []string{sessionCookieName, "viniplay_csrf"} {
		c.W.Header().Add("Set-Cookie", serializeCookie(name, "", cookieAttrs{
			path: "/", expires: "Thu, 01 Jan 1970 00:00:00 GMT", secure: o.secure, partitioned: o.partitioned, sameSite: o.sameSite,
		}))
	}
}

func (a *App) setCsrfCookie(c *Ctx, token string) {
	o := a.baseCookieOptions(c.Secure)
	c.W.Header().Add("Set-Cookie", serializeCookie("viniplay_csrf", token, cookieAttrs{
		hasMaxAge: true, maxAgeSec: sessionMaxAgeMs / 1000, path: "/",
		expires: time.Now().Add(sessionMaxAgeMs * time.Millisecond).UTC().Format(http.TimeFormat),
		secure:  o.secure, partitioned: o.partitioned, sameSite: o.sameSite,
	}))
}

// ensureCsrfToken mirrors src/security.js ensureCsrfToken().
func (a *App) ensureCsrfToken(c *Ctx, forceRotate bool) string {
	s := c.Session
	if s == nil || s.destroyed {
		return ""
	}
	tok, _ := s.Get("csrfToken").(string)
	if forceRotate || tok == "" {
		tok = randomHex(32)
		s.Set("csrfToken", tok)
	}
	existing, ok := cookieValue(c.R, "viniplay_csrf")
	if forceRotate || !ok || existing != tok {
		a.setCsrfCookie(c, tok)
	}
	return tok
}

func tokensMatchSafe(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// csrfProtection mirrors src/security.js csrfProtection. Returns false when the request was rejected.
func (a *App) csrfProtection(c *Ctx) bool {
	if c.Session.LoggedIn() {
		a.ensureCsrfToken(c, false)
	}
	method := strings.ToUpper(c.R.Method)
	if method == "GET" || method == "HEAD" || method == "OPTIONS" {
		return true
	}
	secFetchSite := strings.ToLower(c.R.Header.Get("Sec-Fetch-Site"))
	if secFetchSite == "cross-site" {
		log.Printf("[SECURITY_CSRF] Blocked cross-site %s %s (Sec-Fetch-Site: cross-site)", method, c.R.URL.RequestURI())
		c.JSON(403, Obj("error", "Cross-site request blocked."))
		return false
	}
	origin := c.R.Header.Get("Origin")
	if origin != "" {
		originHost := ""
		if u, err := url.Parse(origin); err == nil && u.Scheme != "" && u.Host != "" {
			originHost = strings.ToLower(u.Host)
			// WHATWG URL drops default ports from host
			if (u.Scheme == "http" && strings.HasSuffix(originHost, ":80")) || (u.Scheme == "https" && strings.HasSuffix(originHost, ":443")) {
				originHost = originHost[:strings.LastIndexByte(originHost, ':')]
			}
		}
		allowed := map[string]bool{}
		if h := strings.ToLower(strings.TrimSpace(c.R.Host)); h != "" {
			allowed[h] = true
		}
		if fh := strings.ToLower(strings.TrimSpace(strings.Split(c.R.Header.Get("X-Forwarded-Host"), ",")[0])); fh != "" {
			allowed[fh] = true
		}
		if originHost == "" || !allowed[originHost] {
			log.Printf("[SECURITY_CSRF] Blocked %s %s from mismatched Origin: %s", method, c.R.URL.RequestURI(), origin)
			c.JSON(403, Obj("error", "Invalid request origin."))
			return false
		}
	}
	if c.Session.LoggedIn() {
		nativeLogger := c.R.URL.Path == "/api/logs/client" && c.R.Header.Get("User-Agent") == "ViniPlayAndroid/1.0" && origin == "" && secFetchSite == ""
		if !nativeLogger {
			provided := c.R.Header.Get("X-Csrf-Token")
			if provided == "" {
				provided = c.R.URL.Query().Get("_csrf")
			}
			if provided == "" {
				if m, ok := c.Body.(OM); ok {
					provided, _ = m.Get("_csrf").(string)
				}
			}
			tok, _ := c.Session.Get("csrfToken").(string)
			if !tokensMatchSafe(provided, tok) {
				log.Printf("[SECURITY_CSRF] Missing or invalid CSRF token on %s %s for user %v", method, c.R.URL.RequestURI(), JSString(c.Session.Get("userId")))
				c.JSON(403, Obj("error", "Invalid or missing CSRF token."))
				return false
			}
		}
	}
	return true
}

// isValidHttpStreamUrl mirrors src/security.js.
func isValidHttpStreamURL(raw any) bool {
	s, ok := raw.(string)
	if !ok {
		return false
	}
	t := strings.TrimSpace(s)
	if t == "" || len(t) > 4096 || strings.ContainsAny(t, "\r\n\x00") {
		return false
	}
	u, err := url.Parse(t)
	if err != nil || u.Host == "" && u.Opaque == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

var ffmpegTokenRe = regexp.MustCompile(`(?:[^\s"]+|"[^"]*")+`)

// buildSafeFfmpegArgs mirrors src/security.js: tokenizes a template without a shell.
func buildSafeFfmpegArgs(template string, replacements [][2]string) []string {
	raw := ffmpegTokenRe.FindAllString(template, -1)
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		tok = strings.TrimPrefix(tok, `"`)
		tok = strings.TrimSuffix(tok, `"`)
		for _, rep := range replacements {
			if strings.Contains(tok, rep[0]) {
				clean := strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(rep[1])
				tok = strings.ReplaceAll(tok, rep[0], clean)
			}
		}
		out = append(out, tok)
	}
	return out
}
