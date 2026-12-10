package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Sessions are compatible with express-session + connect-sqlite3: same signed `connect.sid`
// cookie, same `sessions(sid, expired, sess)` table and JSON layout, so a session opened by one
// server is valid on the other (and existing logins survive the migration).

const (
	sessionCookieName = "connect.sid"
	sessionMaxAgeMs   = 30 * 24 * 60 * 60 * 1000
)

// Session is one user session.
type Session struct {
	ID          string
	Data        OM // session fields, without "cookie"
	cookie      OM
	loaded      bool // existed in the store when the request started
	origHash    string
	origID      string
	destroyed   bool
	secureReq   bool
	initialized bool
}

// Get returns a session field (nil when absent).
func (s *Session) Get(k string) any {
	if s == nil || s.destroyed {
		return nil
	}
	return s.Data.Get(k)
}

// Set sets a session field.
func (s *Session) Set(k string, v any) {
	if s == nil || s.destroyed {
		return
	}
	s.Data.Set(k, v)
}

// UserID returns the logged-in user id, or 0.
func (s *Session) UserID() int64 { return Int64(s.Get("userId")) }

// LoggedIn mirrors `req.session && req.session.userId`.
func (s *Session) LoggedIn() bool { return Truthy(s.Get("userId")) }

func (s *Session) hash() string { return JSONStringify(s.Data) }

func (a *App) signSID(sid string) string {
	mac := hmac.New(sha256.New, []byte(a.sessionSecret))
	mac.Write([]byte(sid))
	return sid + "." + strings.TrimRight(base64.StdEncoding.EncodeToString(mac.Sum(nil)), "=")
}

func (a *App) unsignSID(val string) (string, bool) {
	if !strings.HasPrefix(val, "s:") {
		return "", false
	}
	val = val[2:]
	i := strings.LastIndexByte(val, '.')
	if i < 0 {
		return "", false
	}
	sid := val[:i]
	expected := a.signSID(sid)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(val)) != 1 {
		return "", false
	}
	return sid, true
}

func newSID() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// cookieValue returns the first value of cookie `name`, decoded like the `cookie` npm package.
func cookieValue(r *http.Request, name string) (string, bool) {
	for _, part := range strings.Split(r.Header.Get("Cookie"), ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(k) != name {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		if dec, err := url.PathUnescape(v); err == nil {
			return dec, true
		}
		return v, true
	}
	return "", false
}

// newSessionCookie builds the cookie object a new session gets (express-session Cookie#data).
func (a *App) newSessionCookie(secureReq bool) OM {
	opts := a.baseCookieOptions(secureReq)
	c := OM{{"originalMaxAge", int64(sessionMaxAgeMs)}}
	if opts.partitioned {
		c = append(c, KV{"partitioned", true})
	}
	c = append(c, KV{"expires", isoTime(time.Now().Add(sessionMaxAgeMs * time.Millisecond))},
		KV{"secure", opts.secure}, KV{"httpOnly", true}, KV{"path", "/"}, KV{"sameSite", opts.sameSite})
	return c
}

// loadSession reads the session for this request (or starts an empty one).
func (a *App) loadSession(r *http.Request, secureReq bool) *Session {
	s := &Session{secureReq: secureReq, initialized: true}
	if raw, ok := cookieValue(r, sessionCookieName); ok {
		if sid, ok := a.unsignSID(raw); ok {
			row, err := a.db.Get("SELECT sess FROM sessions WHERE sid = ? AND ? <= expired", sid, nowMs())
			if err == nil && row != nil {
				if v, err := ParseJSON([]byte(JSString(row.Get("sess")))); err == nil {
					if obj, ok := v.(OM); ok {
						s.ID, s.loaded = sid, true
						if c, ok := obj.Get("cookie").(OM); ok {
							s.cookie = c
						}
						obj.Delete("cookie")
						s.Data = obj
					}
				}
			}
		}
	}
	if !s.loaded {
		s.ID = newSID()
		s.Data = OM{}
		s.cookie = a.newSessionCookie(secureReq)
	} else {
		// express-session touches loaded sessions: the expiry restarts from now.
		if s.cookie == nil {
			s.cookie = a.newSessionCookie(secureReq)
		}
		maxAge := Int64(s.cookie.Get("originalMaxAge"))
		if maxAge > 0 {
			s.cookie.Set("expires", isoTime(time.Now().Add(time.Duration(maxAge)*time.Millisecond)))
		}
	}
	s.origHash, s.origID = s.hash(), s.ID
	return s
}

// Regenerate replaces the session with a new empty one (express-session regenerate()).
func (a *App) regenerateSession(s *Session) {
	if s.loaded {
		_, _, _ = a.db.Run("DELETE FROM sessions WHERE sid = ?", s.ID)
	}
	s.ID = newSID()
	s.Data = OM{}
	s.cookie = a.newSessionCookie(s.secureReq)
	s.loaded = false
}

// Destroy deletes the session from the store (express-session destroy()).
func (a *App) destroySession(s *Session) error {
	_, _, err := a.db.Run("DELETE FROM sessions WHERE sid = ?", s.ID)
	s.destroyed = true
	return err
}

func (s *Session) modified() bool { return s.ID != s.origID || s.hash() != s.origHash }

// commitSession saves/touches the session and sets its cookie; called before headers are written.
func (a *App) commitSession(w http.ResponseWriter, s *Session) {
	if s == nil || s.destroyed || !s.initialized {
		return
	}
	maxAge := Int64(s.cookie.Get("originalMaxAge"))
	if maxAge <= 0 {
		maxAge = 24 * 60 * 60 * 1000
	}
	expired := nowMs() + maxAge
	if s.modified() {
		full := append(OM{{"cookie", s.cookie}}, s.Data...)
		if _, _, err := a.db.Run("INSERT OR REPLACE INTO sessions VALUES (?, ?, ?)", s.ID, expired, JSONStringify(full)); err != nil {
			log.Printf("[SESSION] Failed to save session: %v", err)
		}
		secure, _ := s.cookie.Get("secure").(bool)
		if secure && !s.secureReq {
			return // express-session never sends a Secure cookie over plain HTTP
		}
		http.Header(w.Header()).Add("Set-Cookie", serializeCookie(sessionCookieName, "s:"+a.signSID(s.ID), cookieAttrs{
			expires:     JSString(s.cookie.Get("expires")),
			httpOnly:    true,
			secure:      secure,
			partitioned: Truthy(s.cookie.Get("partitioned")),
			sameSite:    JSString(s.cookie.Get("sameSite")),
			path:        "/",
		}))
	} else if s.loaded {
		_, _, _ = a.db.Run("UPDATE sessions SET expired=? WHERE sid = ? AND ? <= expired", expired, s.ID, nowMs())
	}
}

// cookieAttrs are the attributes serialized after a cookie value.
type cookieAttrs struct {
	maxAgeSec   int64
	hasMaxAge   bool
	path        string
	expires     string // ISO time or RFC1123 string
	httpOnly    bool
	secure      bool
	partitioned bool
	sameSite    string
}

// serializeCookie mirrors the `cookie` npm package (attribute order included).
func serializeCookie(name, value string, o cookieAttrs) string {
	var b strings.Builder
	b.WriteString(name + "=" + encodeURIComponent(value))
	if o.hasMaxAge {
		b.WriteString("; Max-Age=" + itoa(o.maxAgeSec))
	}
	if o.path != "" {
		b.WriteString("; Path=" + o.path)
	}
	if o.expires != "" {
		if t, err := time.Parse(time.RFC3339Nano, o.expires); err == nil {
			b.WriteString("; Expires=" + t.UTC().Format(http.TimeFormat))
		} else {
			b.WriteString("; Expires=" + o.expires)
		}
	}
	if o.httpOnly {
		b.WriteString("; HttpOnly")
	}
	if o.secure {
		b.WriteString("; Secure")
	}
	if o.partitioned {
		b.WriteString("; Partitioned")
	}
	switch strings.ToLower(o.sameSite) {
	case "strict":
		b.WriteString("; SameSite=Strict")
	case "lax":
		b.WriteString("; SameSite=Lax")
	case "none":
		b.WriteString("; SameSite=None")
	}
	return b.String()
}

// encodeURIComponent mirrors JavaScript's encodeURIComponent.
func encodeURIComponent(s string) string {
	const keep = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if strings.IndexByte(keep, c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}
