package app

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// App is the ViniPlay server.
type App struct {
	cfg           *Config
	db            *DB
	sessionSecret string
	routes        []*route
	proxy         *httputil.ReverseProxy
	mu            sync.Mutex

	settingsMu            sync.Mutex
	settingsValidatedOnce bool
	logoSettings          logoSettings
	onSettingsSaved       func()

	vapid        VapidKeys
	vapidContact string
}

// Handler is a route handler or middleware; it returns false to stop the chain.
type Handler func(c *Ctx) bool

type route struct {
	method   string
	segments []string
	handlers []Handler
	pattern  string
}

// Ctx is the per-request context (Express req/res equivalent).
type Ctx struct {
	a       *App
	W       *respWriter
	R       *http.Request
	Session *Session
	Body    any // parsed JSON / urlencoded body (OM, []any, or nil)
	RawBody []byte
	Params  map[string]string
	Secure  bool
	IP      string // Express req.ip
	RawIP   string // req.clientIp (raw X-Forwarded-For or socket address)
}

// respWriter commits the session right before the response headers are written.
type respWriter struct {
	http.ResponseWriter
	c       *Ctx
	wrote   bool
	status  int
	written int64
}

func (w *respWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	w.status = code
	if w.c != nil && w.c.Session != nil {
		w.c.a.commitSession(w.ResponseWriter, w.c.Session)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *respWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.written += int64(n)
	return n, err
}

func (w *respWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *respWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// JSON sends a JSON response like res.status(code).json(v).
func (c *Ctx) JSON(code int, v any) bool {
	b, err := marshalNoEscape(v)
	if err != nil {
		b = []byte("null")
	}
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.W.Header().Set("Content-Length", itoa(int64(len(b))))
	c.W.WriteHeader(code)
	_, _ = c.W.Write(b)
	return false
}

// Send sends a text response like res.status(code).send(string).
func (c *Ctx) Send(code int, text string) bool {
	if c.W.Header().Get("Content-Type") == "" {
		c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	c.W.Header().Set("Content-Length", itoa(int64(len(text))))
	c.W.WriteHeader(code)
	_, _ = io.WriteString(c.W, text)
	return false
}

// SendStatus mirrors res.sendStatus(code).
func (c *Ctx) SendStatus(code int) bool {
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	return c.Send(code, http.StatusText(code))
}

// NoContent sends an empty response (res.status(204).end()).
func (c *Ctx) NoContent(code int) bool {
	c.W.WriteHeader(code)
	return false
}

// BodyMap returns the parsed body as an object (empty when absent or not an object).
func (c *Ctx) BodyMap() OM {
	if m, ok := c.Body.(OM); ok {
		return m
	}
	return OM{}
}

// Q returns a query-string parameter (first value), like req.query.x for simple values.
func (c *Ctx) Q(name string) (string, bool) {
	vals, ok := c.R.URL.Query()[name]
	if !ok || len(vals) == 0 {
		return "", false
	}
	return vals[0], true
}

// Handle registers a route; patterns use Express syntax (":param", "*").
func (a *App) Handle(method, pattern string, handlers ...Handler) {
	segs := strings.Split(strings.Trim(pattern, "/"), "/")
	if pattern == "/" {
		segs = nil
	}
	a.routes = append(a.routes, &route{method: method, segments: segs, handlers: handlers, pattern: pattern})
}

func (r *route) match(method, p string) (map[string]string, bool) {
	if r.method != method && !(method == "HEAD" && r.method == "GET") {
		return nil, false
	}
	if len(r.segments) == 1 && r.segments[0] == "*" {
		return map[string]string{}, true
	}
	p = strings.TrimSuffix(p, "/") // Express is not strict about trailing slashes
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if p == "" {
		parts = nil
	}
	if len(parts) != len(r.segments) {
		return nil, false
	}
	params := map[string]string{}
	for i, s := range r.segments {
		if strings.HasPrefix(s, ":") {
			if parts[i] == "" {
				return nil, false
			}
			v, err := url.PathUnescape(parts[i])
			if err != nil {
				v = parts[i]
			}
			params[s[1:]] = v
		} else if !strings.EqualFold(s, parts[i]) {
			return nil, false
		}
	}
	return params, true
}

func (a *App) findRoute(method, p string) (*route, map[string]string) {
	for _, r := range a.routes {
		if params, ok := r.match(method, p); ok {
			return r, params
		}
	}
	return nil, nil
}

// ServeHTTP is the request pipeline (mirrors the middleware order of server.js).
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Unported routes go to the legacy Node server untouched.
	rt, params := a.findRoute(r.Method, r.URL.Path)
	isStatic := (r.Method == "GET" || r.Method == "HEAD") && a.staticFile(r.URL.Path) != ""
	if rt == nil && !isStatic && a.proxy != nil {
		a.proxy.ServeHTTP(w, r)
		return
	}
	if a.cfg.FrameAncestors != "" {
		w.Header().Set("Content-Security-Policy", "frame-ancestors "+a.cfg.FrameAncestors)
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
		w.Header().Set("Cache-Control", "private, no-cache, must-revalidate")
	}
	if isStatic {
		a.serveStatic(w, r, a.staticFile(r.URL.Path), false)
		return
	}
	c := &Ctx{a: a, R: r, Params: params, Secure: a.cfg.TrustProxy.reqSecure(r), IP: a.cfg.TrustProxy.reqIP(r), RawIP: rawClientIP(r)}
	c.W = &respWriter{ResponseWriter: w, c: c}
	if rt == nil {
		c.notFound()
		return
	}
	if !a.parseBody(c) {
		return
	}
	c.Session = a.loadSession(r, c.Secure)
	if !a.csrfProtection(c) {
		return
	}
	p := r.URL.Path
	if p != "/api/events" && p != "/api/image-proxy" && !strings.HasPrefix(p, "/api/logos/channel/") {
		info := "No session"
		if c.Session.LoggedIn() {
			info = fmt.Sprintf("User ID: %s, Admin: %s, DVR: %s", JSString(c.Session.Get("userId")), JSString(c.Session.Get("isAdmin")), JSString(c.Session.Get("canUseDvr")))
		}
		log.Printf("[HTTP_TRACE] %s %s - IP: %s - Session: [%s]", r.Method, r.URL.RequestURI(), c.RawIP, info)
	}
	for _, h := range rt.handlers {
		if !h(c) {
			break
		}
	}
	if !c.W.wrote {
		c.W.WriteHeader(http.StatusOK)
	}
}

func (c *Ctx) notFound() {
	msg := fmt.Sprintf("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>Error</title>\n</head>\n<body>\n<pre>Cannot %s %s</pre>\n</body>\n</html>\n", c.R.Method, c.R.URL.Path)
	c.W.Header().Set("Content-Security-Policy", "default-src 'none'")
	c.W.Header().Set("X-Content-Type-Options", "nosniff")
	c.Send(404, msg)
}

const jsonBodyLimit = 100 * 1024

// parseBody mirrors bodyParser.json() + bodyParser.urlencoded({extended:true}).
func (a *App) parseBody(c *Ctx) bool {
	ct, _, _ := mime.ParseMediaType(c.R.Header.Get("Content-Type"))
	if c.R.Body == nil || (ct != "application/json" && ct != "application/x-www-form-urlencoded") {
		return true
	}
	data, err := io.ReadAll(io.LimitReader(c.R.Body, jsonBodyLimit+1))
	if err != nil {
		c.Send(400, "Bad Request")
		return false
	}
	if len(data) > jsonBodyLimit {
		c.Send(413, "PayloadTooLargeError: request entity too large")
		return false
	}
	c.RawBody = data
	c.R.Body = io.NopCloser(bytes.NewReader(data))
	if len(bytes.TrimSpace(data)) == 0 {
		return true
	}
	if ct == "application/json" {
		v, err := ParseJSON(data)
		if err != nil {
			c.Send(400, "SyntaxError: "+err.Error())
			return false
		}
		switch v.(type) {
		case OM, []any:
			c.Body = v
		default:
			c.Send(400, "SyntaxError: strict mode only accepts objects and arrays")
			return false
		}
		return true
	}
	vals, err := url.ParseQuery(string(data))
	if err == nil {
		o := OM{}
		for k, vs := range vals {
			if len(vs) == 1 {
				o.Set(k, vs[0])
			} else {
				arr := make([]any, len(vs))
				for i, s := range vs {
					arr[i] = s
				}
				o.Set(k, arr)
			}
		}
		c.Body = o
	}
	return true
}

// staticFile returns the file under public/ that express.static would serve, or "".
func (a *App) staticFile(urlPath string) string {
	p, err := url.PathUnescape(urlPath)
	if err != nil || strings.Contains(p, "\x00") {
		return ""
	}
	clean := path.Clean("/" + p)
	for _, part := range strings.Split(clean, "/") {
		if strings.HasPrefix(part, ".") {
			return "" // dotfiles are ignored by express.static
		}
	}
	full := filepath.Join(a.cfg.PublicDir, filepath.FromSlash(clean))
	st, err := os.Stat(full)
	if err != nil {
		return ""
	}
	if st.IsDir() {
		if !strings.HasSuffix(urlPath, "/") {
			return ""
		}
		full = filepath.Join(full, "index.html")
		if st, err := os.Stat(full); err != nil || st.IsDir() {
			return ""
		}
	}
	return full
}

// serveStatic mirrors express.static (with server.js setHeaders) and res.sendFile.
func (a *App) serveStatic(w http.ResponseWriter, r *http.Request, file string, noStoreHTML bool) {
	f, err := os.Open(file)
	if err != nil {
		http.Error(w, "Not Found", 404)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "Not Found", 404)
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "public, max-age=0")
	h.Set("ETag", fmt.Sprintf(`W/"%x-%x"`, st.Size(), st.ModTime().UnixMilli()))
	if ct := mime.TypeByExtension(filepath.Ext(file)); ct != "" {
		h.Set("Content-Type", ct)
	}
	lower := strings.ToLower(file)
	if noStoreHTML {
		if strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".js") || strings.HasSuffix(lower, ".css") {
			h.Set("Cache-Control", "no-store, no-cache, must-revalidate")
		}
	} else if strings.HasSuffix(file, "index.html") || strings.HasSuffix(file, ".js") || strings.HasSuffix(file, ".css") {
		h.Set("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
		h.Set("Pragma", "no-cache")
		h.Set("Expires", "0")
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// newProxy forwards unported routes to the legacy Node server, keeping the client's identity:
// Host and X-Forwarded-* are passed through, and X-Forwarded-For is set to the real peer when
// absent so Node never mistakes proxied clients for local ones.
func newProxy(upstream string) *httputil.ReverseProxy {
	target, err := url.Parse(upstream)
	if err != nil {
		log.Fatalf("[PROXY] Invalid VINIPLAY_NODE_UPSTREAM: %v", err)
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host"} {
				if v, ok := pr.In.Header[h]; ok {
					pr.Out.Header[h] = v
				}
			}
			if pr.In.Header.Get("X-Forwarded-For") == "" {
				pr.Out.Header.Set("X-Forwarded-For", socketAddr(pr.In))
			}
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("[PROXY] %s %s: %v", r.Method, r.URL.Path, err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}
