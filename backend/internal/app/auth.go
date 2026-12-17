package app

import (
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const bcryptCost = 10

// requireAuth mirrors src/middleware/auth.js: the session user must still exist.
func (a *App) requireAuth(c *Ctx) bool {
	if !c.Session.LoggedIn() {
		return c.JSON(401, Obj("error", "Authentication required."))
	}
	row, err := a.db.Get("SELECT id FROM users WHERE id = ?", c.Session.Get("userId"))
	if err != nil {
		log.Printf("[AUTH_MIDDLEWARE] DB error checking user existence: %v", err)
		return c.JSON(500, Obj("error", "Server error during authentication."))
	}
	if row == nil {
		log.Printf("[AUTH_MIDDLEWARE] User ID %s from session not found in DB. Destroying session.", JSString(c.Session.Get("userId")))
		_ = a.destroySession(c.Session)
		a.clearAuthCookies(c)
		return c.JSON(401, Obj("error", "User account no longer exists. Please log in again."))
	}
	return true
}

func (a *App) requireAdmin(c *Ctx) bool {
	if Truthy(c.Session.Get("isAdmin")) {
		return true
	}
	return c.JSON(403, Obj("error", "Administrator privileges required."))
}

func (a *App) requireDvrAccess(c *Ctx) bool {
	if Truthy(c.Session.Get("canUseDvr")) || Truthy(c.Session.Get("isAdmin")) {
		return true
	}
	return c.JSON(403, Obj("error", "DVR access required."))
}

// sqlArg converts a JSON body value to a SQLite parameter like node-sqlite3 binds JS values.
func sqlArg(v any) any {
	switch x := v.(type) {
	case nil, undefined:
		return nil
	case bool:
		if x {
			return int64(1)
		}
		return int64(0)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		f, _ := x.Float64()
		return f
	case string, int64, float64, int:
		return x
	}
	return JSString(v)
}

func parseAllowedTabs(raw any) any {
	s, ok := raw.(string)
	if !ok || s == "" {
		return nil
	}
	v, err := ParseJSON([]byte(s))
	if err != nil {
		return nil
	}
	if arr, ok := v.([]any); ok {
		return arr
	}
	return nil
}

func userJSON(id, username, isAdmin, canUseDvr, tabs any) OM {
	return Obj("id", id, "username", username, "isAdmin", isAdmin, "canUseDvr", canUseDvr, "allowed_tabs", tabs)
}

func (a *App) registerAuthRoutes() {
	a.Handle("GET", "/api/auth/needs-setup", func(c *Ctx) bool {
		log.Println("[AUTH_API] Received request for /api/auth/needs-setup")
		row, err := a.db.Get("SELECT COUNT(*) as count FROM users WHERE isAdmin = 1")
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		n := Int64(row.Get("count"))
		log.Printf("[AUTH_API] Admin user count: %d. Needs setup: %v", n, n == 0)
		return c.JSON(200, Obj("needsSetup", n == 0))
	})

	a.Handle("POST", "/api/auth/setup-admin", func(c *Ctx) bool {
		log.Println("[AUTH_API] Received request for /api/auth/setup-admin")
		row, err := a.db.Get("SELECT COUNT(*) as count FROM users")
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		if Int64(row.Get("count")) > 0 {
			log.Println("[AUTH_API] Setup attempted but users already exist. Denying setup.")
			return c.JSON(403, Obj("error", "Setup has already been completed."))
		}
		b := c.BodyMap()
		username, password := b.Get("username"), b.Get("password")
		if !Truthy(username) || !Truthy(password) {
			return c.JSON(400, Obj("error", "Username and password are required."))
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(JSString(password)), bcryptCost)
		if err != nil {
			return c.JSON(500, Obj("error", "Error hashing password."))
		}
		now := nowISO()
		id, _, err := a.db.Run("INSERT INTO users (username, password, isAdmin, canUseDvr, created_at, last_login) VALUES (?, ?, 1, 1, ?, ?)", sqlArg(username), string(hash), now, now)
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		s := c.Session
		s.Set("userId", id)
		s.Set("username", username)
		s.Set("isAdmin", true)
		s.Set("canUseDvr", true)
		s.Set("allowed_tabs", nil)
		tok := a.ensureCsrfToken(c, true)
		log.Printf("[AUTH_API] Admin user %q created successfully (ID: %d). Session set.", JSString(username), id)
		return c.JSON(200, Obj("success", true, "csrfToken", tok, "user", userJSON(id, username, true, true, nil)))
	})

	a.Handle("POST", "/api/auth/login", func(c *Ctx) bool {
		log.Println("[AUTH_API] Received request for /api/auth/login")
		b := c.BodyMap()
		username, password := b.Get("username"), b.Get("password")
		ipKey, userKey := c.IP, strings.ToLower(strings.TrimSpace(JSString(username)))
		if wait := max(loginIPFailures.retryAfter(ipKey), loginUserFailures.retryAfter(userKey)); wait > 0 {
			secs := int((wait + time.Second - 1) / time.Second)
			log.Printf("[AUTH_API] Login blocked for username %q from IP %s: too many failed attempts (retry in %ds).", JSString(username), ipKey, secs)
			c.W.Header().Set("Retry-After", strconv.Itoa(secs))
			return c.JSON(429, Obj("error", "Too many failed login attempts. Please wait a few minutes."))
		}
		loginFailed := func() {
			loginIPFailures.fail(ipKey)
			loginUserFailures.fail(userKey)
		}
		user, err := a.db.Get("SELECT * FROM users WHERE username = ?", sqlArg(username))
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		if user == nil {
			loginFailed()
			log.Printf("[AUTH_API] Login failed for username %q: User not found.", JSString(username))
			return c.JSON(401, Obj("error", "Invalid username or password."))
		}
		pw, isStr := password.(string)
		hash, _ := user.Get("password").(string)
		if !isStr || hash == "" {
			return c.JSON(500, Obj("error", "Authentication error."))
		}
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil {
			loginFailed()
			log.Printf("[AUTH_API] Login failed for username %q: Incorrect password.", JSString(username))
			return c.JSON(401, Obj("error", "Invalid username or password."))
		}
		loginIPFailures.reset(ipKey)
		loginUserFailures.reset(userKey)
		a.openUserSession(c, user, "")
		tok := a.ensureCsrfToken(c, true)
		log.Printf("[AUTH_API] User %q (ID: %d) logged in successfully. Session set.", JSString(username), Int64(user.Get("id")))
		return c.JSON(200, Obj("success", true, "csrfToken", tok, "user", userJSON(user.Get("id"), user.Get("username"),
			Int64(user.Get("isAdmin")) == 1, Int64(user.Get("canUseDvr")) == 1, c.Session.Get("allowed_tabs"))))
	})

	if a.cfg.JellyfinSSOEnabled && !a.cfg.JellyfinSSOReady() {
		log.Println("[AUTH_SSO] JELLYFIN_SSO_ENABLED is set but JELLYFIN_SSO_URL / JELLYFIN_SSO_ORIGIN (https) are missing or invalid: SSO disabled.")
	}
	a.Handle("GET", "/api/auth/sso-config", func(c *Ctx) bool {
		if a.cfg.JellyfinSSOReady() {
			return c.JSON(200, Obj("jellyfin", Obj("enabled", true, "parentOrigin", a.cfg.JellyfinSSOOrigin)))
		}
		return c.JSON(200, Obj("jellyfin", Obj("enabled", false)))
	})
	a.Handle("POST", "/api/auth/jellyfin", a.jellyfinSSO)

	a.Handle("POST", "/api/auth/logout", func(c *Ctx) bool {
		log.Println("[AUTH_API] Received request for /api/auth/logout")
		username := JSString(c.Session.Get("username"))
		if !Truthy(c.Session.Get("username")) {
			username = "unknown"
		}
		if err := a.destroySession(c.Session); err != nil {
			return c.JSON(500, Obj("error", "Could not log out."))
		}
		a.clearAuthCookies(c)
		log.Printf("[AUTH_API] User %s logged out. Session destroyed.", username)
		return c.JSON(200, Obj("success", true))
	})

	a.Handle("GET", "/api/auth/status", func(c *Ctx) bool {
		if !c.Session.LoggedIn() {
			return c.JSON(200, Obj("isLoggedIn", false))
		}
		row, err := a.db.Get("SELECT id, username, isAdmin, canUseDvr, allowed_tabs FROM users WHERE id = ?", c.Session.Get("userId"))
		if err != nil || row == nil {
			return c.JSON(200, Obj("isLoggedIn", false))
		}
		isAdmin := Int64(row.Get("isAdmin")) == 1 || Int64(row.Get("id")) == 1
		canUseDvr := Int64(row.Get("canUseDvr")) == 1 || isAdmin
		var tabs any
		if !isAdmin {
			tabs = parseAllowedTabs(row.Get("allowed_tabs"))
		}
		s := c.Session
		s.Set("username", row.Get("username"))
		s.Set("isAdmin", isAdmin)
		s.Set("canUseDvr", canUseDvr)
		s.Set("allowed_tabs", tabs)
		tok := a.ensureCsrfToken(c, false)
		return c.JSON(200, Obj("isLoggedIn", true, "csrfToken", tok, "user", userJSON(row.Get("id"), row.Get("username"), isAdmin, canUseDvr, tabs)))
	})
}

// openUserSession stores the user in the session (login and SSO).
func (a *App) openUserSession(c *Ctx, user OM, authMethod string) {
	var tabs any
	if Int64(user.Get("isAdmin")) != 1 && Int64(user.Get("id")) != 1 {
		tabs = parseAllowedTabs(user.Get("allowed_tabs"))
	}
	now := nowISO()
	_, _, _ = a.db.Run("UPDATE users SET last_login = ?, created_at = COALESCE(created_at, ?) WHERE id = ?", now, now, user.Get("id"))
	s := c.Session
	s.Set("userId", user.Get("id"))
	s.Set("username", user.Get("username"))
	s.Set("isAdmin", Int64(user.Get("isAdmin")) == 1)
	s.Set("canUseDvr", Int64(user.Get("canUseDvr")) == 1)
	s.Set("allowed_tabs", tabs)
	if authMethod != "" {
		s.Set("authMethod", authMethod)
	}
}

// Failed password logins are limited per client IP and per username. The username limit still
// holds when the IP can be spoofed (TRUST_PROXY=true trusts any X-Forwarded-For).
var (
	loginIPFailures   = newFailureLimiter(15*time.Minute, 10)
	loginUserFailures = newFailureLimiter(15*time.Minute, 20)
)

var (
	ssoMu       sync.Mutex
	ssoAttempts = map[string][]time.Time{}
	ssoTokenRe  = regexp.MustCompile(`^[A-Za-z0-9-]{16,128}$`)
)

const (
	ssoWindow      = 10 * time.Minute
	ssoMaxAttempts = 30
)

func ssoRateLimited(ip string) bool {
	ssoMu.Lock()
	defer ssoMu.Unlock()
	now := time.Now()
	var list []time.Time
	for _, t := range ssoAttempts[ip] {
		if now.Sub(t) < ssoWindow {
			list = append(list, t)
		}
	}
	list = append(list, now)
	ssoAttempts[ip] = list
	if len(ssoAttempts) > 5000 {
		ssoAttempts = map[string][]time.Time{}
	}
	return len(list) > ssoMaxAttempts
}

// jellyfinSSO mirrors POST /api/auth/jellyfin: validate a Jellyfin token, then open a session.
func (a *App) jellyfinSSO(c *Ctx) bool {
	if !a.cfg.JellyfinSSOReady() {
		return c.JSON(404, Obj("error", "Not found."))
	}
	if ssoRateLimited(c.IP) {
		return c.JSON(429, Obj("error", "Too many attempts. Please wait a few minutes."))
	}
	token, _ := c.BodyMap().Get("token").(string)
	token = strings.TrimSpace(token)
	if !ssoTokenRe.MatchString(token) {
		return c.JSON(400, Obj("error", "Invalid token."))
	}
	req, _ := http.NewRequest("GET", a.cfg.JellyfinSSOURL+"/Users/Me", nil)
	req.Header.Set("Authorization", `MediaBrowser Token="`+token+`"`)
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		log.Printf("[AUTH_SSO] Could not validate token with Jellyfin: %v", err)
		return c.JSON(502, Obj("error", "Could not reach Jellyfin."))
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return c.JSON(401, Obj("error", "Jellyfin session is not valid."))
	}
	var jf struct {
		Name   any `json:"Name"`
		Policy struct {
			IsDisabled bool `json:"IsDisabled"`
		} `json:"Policy"`
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 || json.NewDecoder(resp.Body).Decode(&jf) != nil {
		log.Printf("[AUTH_SSO] Could not validate token with Jellyfin: HTTP %d", resp.StatusCode)
		return c.JSON(502, Obj("error", "Could not reach Jellyfin."))
	}
	jfName := ""
	if s, ok := jf.Name.(string); ok {
		jfName = strings.TrimSpace(s)
	}
	if jfName == "" {
		return c.JSON(401, Obj("error", "Jellyfin session is not valid."))
	}
	if jf.Policy.IsDisabled {
		return c.JSON(403, Obj("error", "This Jellyfin account is disabled."))
	}
	openSession := func(user OM) bool {
		a.regenerateSession(c.Session)
		a.openUserSession(c, user, "jellyfin")
		tok := a.ensureCsrfToken(c, true)
		log.Printf("[AUTH_SSO] Jellyfin user %q signed in as ViniPlay user %q (ID: %d).", jfName, JSString(user.Get("username")), Int64(user.Get("id")))
		return c.JSON(200, Obj("success", true, "csrfToken", tok, "user", userJSON(user.Get("id"), user.Get("username"),
			Int64(user.Get("isAdmin")) == 1, Int64(user.Get("canUseDvr")) == 1, c.Session.Get("allowed_tabs"))))
	}
	mapped := a.cfg.JellyfinSSOUserMap[strings.ToLower(jfName)]
	lookup := jfName
	if mapped != "" {
		lookup = mapped
	}
	user, err := a.db.Get("SELECT * FROM users WHERE lower(trim(username)) = lower(trim(?))", lookup)
	if err != nil {
		return c.JSON(500, Obj("error", "Authentication error."))
	}
	if user != nil {
		return openSession(user)
	}
	if mapped != "" {
		log.Printf("[AUTH_SSO] Jellyfin user %q is mapped to ViniPlay user %q, which does not exist.", jfName, mapped)
		return c.JSON(403, Obj("error", "No ViniPlay account matches this Jellyfin user.", "code", "NO_ACCOUNT"))
	}
	if !a.cfg.JellyfinSSOAutoCreate {
		log.Printf("[AUTH_SSO] Jellyfin user %q has no ViniPlay account (auto-create disabled).", jfName)
		return c.JSON(403, Obj("error", "No ViniPlay account matches this Jellyfin user.", "code", "NO_ACCOUNT"))
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(randomHex(24)), bcryptCost)
	if err != nil {
		return c.JSON(500, Obj("error", "Authentication error."))
	}
	dvr := int64(0)
	if a.cfg.JellyfinSSOAutoCreateDvr {
		dvr = 1
	}
	id, _, err := a.db.Run("INSERT INTO users (username, password, isAdmin, canUseDvr, created_at) VALUES (?, ?, 0, ?, ?)", jfName, string(hash), dvr, nowISO())
	if err != nil {
		return c.JSON(500, Obj("error", "Authentication error."))
	}
	log.Printf("[AUTH_SSO] Created ViniPlay user %q (ID: %d) from Jellyfin sign-in.", jfName, id)
	created, _ := a.db.Get("SELECT * FROM users WHERE id = ?", id)
	if created == nil {
		return c.JSON(500, Obj("error", "Authentication error."))
	}
	return openSession(created)
}

func (a *App) registerUserRoutes() {
	a.Handle("GET", "/api/users", a.requireAdmin, func(c *Ctx) bool {
		rows, err := a.db.All("SELECT id, username, isAdmin, canUseDvr, allowed_sources, allowed_tabs, created_at, last_login FROM users ORDER BY id ASC")
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		return c.JSON(200, rows)
	})

	a.Handle("POST", "/api/users", a.requireAdmin, func(c *Ctx) bool {
		b := c.BodyMap()
		username, password := b.Get("username"), b.Get("password")
		if !Truthy(username) || !Truthy(password) {
			return c.JSON(400, Obj("error", "Username and password are required."))
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(JSString(password)), bcryptCost)
		if err != nil {
			return c.JSON(500, Obj("error", "Error hashing password"))
		}
		isAdmin := Truthy(b.Get("isAdmin"))
		srcs, tabs := allowedLists(b, isAdmin)
		dvr := int64(0)
		if Truthy(b.Get("canUseDvr")) || isAdmin {
			dvr = 1
		}
		id, _, err := a.db.Run("INSERT INTO users (username, password, isAdmin, canUseDvr, allowed_sources, allowed_tabs, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			sqlArg(username), string(hash), boolInt(isAdmin), dvr, srcs, tabs, nowISO())
		if err != nil {
			return c.JSON(400, Obj("error", "Username already exists."))
		}
		log.Printf("[USER_API] User %q added successfully (ID: %d).", JSString(username), id)
		return c.JSON(200, Obj("success", true, "id", id))
	})

	a.Handle("PUT", "/api/users/:id", a.requireAdmin, func(c *Ctx) bool {
		id := c.Params["id"]
		b := c.BodyMap()
		username, password := b.Get("username"), b.Get("password")
		n, _ := JSNumber(id)
		isAdmin := Truthy(b.Get("isAdmin")) || n == 1
		srcs, tabs := allowedLists(b, isAdmin)
		dvr := Truthy(b.Get("canUseDvr")) || isAdmin
		self := LooseEq(c.Session.Get("userId"), id)

		if self && !Truthy(b.Get("isAdmin")) {
			row, err := a.db.Get("SELECT COUNT(*) as count FROM users WHERE isAdmin = 1")
			if err != nil {
				return c.JSON(500, Obj("error", err.Error()))
			}
			if Int64(row.Get("count")) <= 1 {
				return c.JSON(403, Obj("error", "Cannot remove the last administrator."))
			}
		}
		var err error
		if Truthy(password) {
			hash, herr := bcrypt.GenerateFromPassword([]byte(JSString(password)), bcryptCost)
			if herr != nil {
				return c.JSON(500, Obj("error", "Error hashing password"))
			}
			_, _, err = a.db.Run("UPDATE users SET username = ?, password = ?, password_plain = NULL, isAdmin = ?, canUseDvr = ?, allowed_sources = ?, allowed_tabs = ? WHERE id = ?",
				sqlArg(username), string(hash), boolInt(isAdmin), boolInt(dvr), srcs, tabs, id)
		} else {
			_, _, err = a.db.Run("UPDATE users SET username = ?, isAdmin = ?, canUseDvr = ?, allowed_sources = ?, allowed_tabs = ? WHERE id = ?",
				sqlArg(username), boolInt(isAdmin), boolInt(dvr), srcs, tabs, id)
		}
		if err != nil {
			return c.JSON(500, Obj("error", err.Error()))
		}
		if self {
			s := c.Session
			s.Set("username", username)
			s.Set("isAdmin", isAdmin)
			s.Set("canUseDvr", dvr)
			if arr, ok := b.Get("allowed_tabs").([]any); ok && !isAdmin {
				s.Set("allowed_tabs", arr)
			} else {
				s.Set("allowed_tabs", nil)
			}
		}
		log.Printf("[USER_API] User %s updated successfully.", id)
		return c.JSON(200, Obj("success", true))
	})
}

// allowedLists mirrors the allowed_sources / allowed_tabs serialization of the user routes.
func allowedLists(b OM, isAdmin bool) (any, any) {
	var srcs, tabs any
	if !isAdmin && Truthy(b.Get("allowed_sources")) {
		srcs = JSONStringify(b.Get("allowed_sources"))
	}
	if arr, ok := b.Get("allowed_tabs").([]any); ok && !isAdmin {
		tabs = JSONStringify(arr)
	}
	return srcs, tabs
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
