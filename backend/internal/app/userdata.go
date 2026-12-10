package app

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
)

// VapidKeys are the Web Push application server keys (same JSON file as the web-push npm package).
type VapidKeys struct {
	PublicKey  string `json:"publicKey"`
	PrivateKey string `json:"privateKey"`
}

// loadOrCreateVapidKeys mirrors src/push.js.
func (a *App) loadOrCreateVapidKeys() {
	if data, err := os.ReadFile(a.cfg.VapidKeysPath); err == nil {
		log.Println("[Push] Loading existing VAPID keys...")
		if v, err := ParseJSON(data); err == nil {
			if o, ok := v.(OM); ok {
				a.vapid.PublicKey, _ = o.Get("publicKey").(string)
				a.vapid.PrivateKey, _ = o.Get("privateKey").(string)
			}
		}
	} else {
		log.Println("[Push] VAPID keys not found. Generating new keys...")
		key, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			log.Printf("[Push] FATAL: Could not load or generate VAPID keys. %v", err)
			return
		}
		a.vapid.PublicKey = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
		a.vapid.PrivateKey = base64.RawURLEncoding.EncodeToString(key.Bytes())
		out := Obj("publicKey", a.vapid.PublicKey, "privateKey", a.vapid.PrivateKey)
		if err := os.WriteFile(a.cfg.VapidKeysPath, []byte(JSONStringifyIndent(out)), 0o644); err != nil {
			log.Printf("[Push] FATAL: Could not load or generate VAPID keys. %v", err)
			return
		}
		log.Println("[Push] New VAPID keys generated and saved.")
	}
	a.vapidContact = os.Getenv("VAPID_CONTACT_EMAIL")
	if a.vapidContact == "" {
		a.vapidContact = "mailto:admin@example.com"
	}
	log.Printf("[Push] Setting VAPID contact to: %s", a.vapidContact)
}

// parseFloatJS mirrors parseFloat(String(v)) (NaN -> ok=false).
func parseFloatJS(v any) (float64, bool) {
	s := strings.TrimLeft(JSString(v), " \t\n\r\v\f")
	end := 0
	seenDigit, seenDot, seenExp := false, false, false
	for end < len(s) {
		ch := s[end]
		switch {
		case ch >= '0' && ch <= '9':
			seenDigit = true
		case (ch == '+' || ch == '-') && (end == 0 || s[end-1] == 'e' || s[end-1] == 'E'):
		case ch == '.' && !seenDot && !seenExp:
			seenDot = true
		case (ch == 'e' || ch == 'E') && seenDigit && !seenExp:
			seenExp = true
		default:
			goto done
		}
		end++
	}
done:
	for end > 0 && strings.ContainsRune("eE+-.", rune(s[end-1])) && !(s[end-1] == '.' && seenDigit) {
		end--
	}
	if strings.HasPrefix(s, "Infinity") || strings.HasPrefix(s, "+Infinity") {
		return math.Inf(1), true
	}
	if strings.HasPrefix(s, "-Infinity") {
		return math.Inf(-1), true
	}
	f, err := strconv.ParseFloat(s[:end], 64)
	if err != nil {
		return math.NaN(), false
	}
	return f, true
}

func (a *App) registerUserDataRoutes() {
	// --- user settings (src/routes/settings.js) ---
	a.Handle("POST", "/api/user/settings", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		key := b.Get("key")
		if !Truthy(key) {
			return c.JSON(400, Obj("error", "A setting key is required."))
		}
		value := b.Get("value")
		var valueJSON any
		if value != nil || b.Has("value") {
			valueJSON = JSONStringify(value)
		}
		userID := c.Session.Get("userId")
		if _, _, err := a.db.Run(`INSERT INTO user_settings (user_id, key, value) VALUES (?, ?, ?)
         ON CONFLICT(user_id, key) DO UPDATE SET value = excluded.value`, userID, sqlArg(key), valueJSON); err != nil {
			log.Printf("[API] Error saving user setting for user %s, key %s: %v", JSString(userID), JSString(key), err)
			return c.JSON(500, Obj("error", "Could not save user setting."))
		}
		global := a.getSettings()
		us, err := a.userSettings(userID)
		if err != nil {
			return c.JSON(500, Obj("error", "Could not retrieve updated settings."))
		}
		return c.JSON(200, Obj("success", true, "settings", mergeSettings(global, us)))
	})

	// --- watch progress (src/routes/progress.js) ---
	a.Handle("GET", "/api/progress/:contentType/:contentId", a.requireAuth, func(c *Ctx) bool {
		ct, cid := c.Params["contentType"], c.Params["contentId"]
		uid := c.Session.Get("userId")
		const q = `SELECT progress_seconds, duration_seconds, updated_at FROM watch_progress WHERE user_id = ? AND content_type = ? AND content_id = ?`
		row, err := a.db.Get(q, uid, ct, cid)
		if err != nil {
			return c.JSON(500, Obj("error", "Database error"))
		}
		if row != nil {
			return c.JSON(200, row)
		}
		if ct == "dvr_recording" {
			rec, err := a.db.Get("SELECT job_id FROM dvr_recordings WHERE id = ? OR filePath LIKE ?", cid, "%"+cid+"%")
			if err == nil && rec != nil && Truthy(rec.Get("job_id")) {
				jobRow, err := a.db.Get(`SELECT progress_seconds, duration_seconds, updated_at FROM watch_progress WHERE user_id = ? AND content_type = 'dvr_job' AND content_id = ?`, uid, JSString(rec.Get("job_id")))
				if err == nil && jobRow != nil {
					return c.JSON(200, jobRow)
				}
			}
		}
		return c.JSON(200, nil)
	})

	a.Handle("POST", "/api/progress", a.requireAuth, func(c *Ctx) bool {
		// body-parser: JSON bodies are already parsed; text/* bodies (sendBeacon) are JSON text.
		var data any = OM{}
		if c.Body != nil {
			data = c.Body
		} else if strings.HasPrefix(strings.ToLower(c.R.Header.Get("Content-Type")), "text/") {
			raw, _ := io.ReadAll(io.LimitReader(c.R.Body, jsonBodyLimit+1))
			if len(raw) > jsonBodyLimit {
				return c.Send(413, "PayloadTooLargeError: request entity too large")
			}
			v, err := ParseJSON(raw)
			if err != nil {
				return c.JSON(400, Obj("error", "Invalid JSON payload"))
			}
			data = v
		}
		if !Truthy(data) {
			return c.JSON(400, Obj("error", "Payload missing"))
		}
		m, _ := data.(OM)
		contentType, contentID := m.Get("contentType"), m.Get("contentId")
		if !Truthy(contentType) || !Truthy(contentID) {
			return c.JSON(400, Obj("error", "contentType and contentId are required"))
		}
		prog, ok := parseFloatJS(m.Get("progressSeconds"))
		if !ok {
			prog = 0
		}
		dur, ok := parseFloatJS(m.Get("durationSeconds"))
		if !ok {
			dur = 0
		}
		prog, dur = math.Max(0, prog), math.Max(0, dur)
		uid := c.Session.Get("userId")
		if prog <= 0 || (dur > 0 && prog/dur >= 0.95) {
			if _, _, err := a.db.Run(`DELETE FROM watch_progress WHERE user_id = ? AND content_type = ? AND content_id = ?`, uid, sqlArg(contentType), JSString(contentID)); err != nil {
				log.Printf("[WATCH_PROGRESS] Error clearing progress: %v", err)
			}
			return c.JSON(200, Obj("success", true, "cleared", true))
		}
		if _, _, err := a.db.Run(`INSERT INTO watch_progress (user_id, content_type, content_id, progress_seconds, duration_seconds, updated_at)
             VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
             ON CONFLICT(user_id, content_type, content_id) DO UPDATE SET
                progress_seconds = excluded.progress_seconds,
                duration_seconds = excluded.duration_seconds,
                updated_at = CURRENT_TIMESTAMP`, uid, sqlArg(contentType), JSString(contentID), prog, dur); err != nil {
			return c.JSON(500, Obj("error", "Database error"))
		}
		return c.JSON(200, Obj("success", true, "progressSeconds", prog, "durationSeconds", dur))
	})

	a.Handle("DELETE", "/api/progress/:contentType/:contentId", a.requireAuth, func(c *Ctx) bool {
		if _, _, err := a.db.Run(`DELETE FROM watch_progress WHERE user_id = ? AND content_type = ? AND content_id = ?`,
			c.Session.Get("userId"), c.Params["contentType"], c.Params["contentId"]); err != nil {
			return c.JSON(500, Obj("error", "Database error"))
		}
		return c.JSON(200, Obj("success", true))
	})

	// --- push notifications (src/routes/notifications.js) ---
	a.Handle("GET", "/api/notifications/vapid-public-key", a.requireAuth, func(c *Ctx) bool {
		if a.vapid.PublicKey == "" {
			return c.JSON(500, Obj("error", "VAPID public key not available on the server."))
		}
		return c.Send(200, a.vapid.PublicKey)
	})

	a.Handle("POST", "/api/notifications/subscribe", a.requireAuth, func(c *Ctx) bool {
		sub := c.BodyMap()
		keys, _ := sub.Get("keys").(OM)
		if !Truthy(sub.Get("endpoint")) || keys == nil || !Truthy(keys.Get("p256dh")) || !Truthy(keys.Get("auth")) {
			return c.JSON(400, Obj("error", "Invalid subscription object."))
		}
		if _, _, err := a.db.Run(`INSERT INTO push_subscriptions (user_id, endpoint, p256dh, auth) VALUES (?, ?, ?, ?)
         ON CONFLICT(endpoint) DO UPDATE SET user_id=excluded.user_id, p256dh=excluded.p256dh, auth=excluded.auth`,
			c.Session.Get("userId"), sqlArg(sub.Get("endpoint")), sqlArg(keys.Get("p256dh")), sqlArg(keys.Get("auth"))); err != nil {
			return c.JSON(500, Obj("error", "Could not save subscription."))
		}
		return c.JSON(201, Obj("success", true))
	})

	a.Handle("POST", "/api/notifications/unsubscribe", a.requireAuth, func(c *Ctx) bool {
		endpoint := c.BodyMap().Get("endpoint")
		if !Truthy(endpoint) {
			return c.JSON(400, Obj("error", "Endpoint is required to unsubscribe."))
		}
		_, n, err := a.db.Run("DELETE FROM push_subscriptions WHERE endpoint = ? AND user_id = ?", sqlArg(endpoint), c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not unsubscribe."))
		}
		if n == 0 {
			return c.JSON(404, Obj("error", "Subscription not found or unauthorized."))
		}
		return c.JSON(200, Obj("success", true))
	})

	a.Handle("POST", "/api/notifications", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		uid := c.Session.Get("userId")
		for _, k := range []string{"channelId", "programTitle", "programStart", "scheduledTime", "programId", "channelName"} {
			if !Truthy(b.Get(k)) {
				log.Printf("[PUSH_API_ERROR] Add notification failed for user %s due to missing data.", JSString(uid))
				return c.JSON(400, Obj("error", "Invalid notification data. All required fields must be provided."))
			}
		}
		orEmpty := func(v any) any {
			if Truthy(v) {
				return sqlArg(v)
			}
			return ""
		}
		id, _, err := a.db.Run(`INSERT INTO notifications (user_id, channelId, channelName, channelLogo, programTitle, programDesc, programStart, programStop, notificationTime, programId, status)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending')`,
			uid, sqlArg(b.Get("channelId")), sqlArg(b.Get("channelName")), orEmpty(b.Get("channelLogo")), sqlArg(b.Get("programTitle")),
			orEmpty(b.Get("programDesc")), sqlArg(b.Get("programStart")), sqlArg(b.Get("programStop")), sqlArg(b.Get("scheduledTime")), sqlArg(b.Get("programId")))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not add notification to the database."))
		}
		go func() {
			subs, err := a.db.All("SELECT id FROM push_subscriptions WHERE user_id = ?", uid)
			if err != nil {
				return
			}
			now := nowISO()
			for _, s := range subs {
				_, _, _ = a.db.Run("INSERT INTO notification_deliveries (notification_id, subscription_id, status, updatedAt) VALUES (?, ?, 'pending', ?)", id, s.Get("id"), now)
			}
			log.Printf("[PUSH_API] Created %d delivery records for notification %d.", len(subs), id)
		}()
		return c.JSON(201, Obj("success", true, "id", id))
	})

	a.Handle("GET", "/api/notifications", a.requireAuth, func(c *Ctx) bool {
		rows, err := a.db.All(`
        SELECT n.id, n.user_id, n.channelId, n.channelName, n.channelLogo, n.programTitle, n.programDesc, n.programStart, n.programStop,
            n.notificationTime as scheduledTime, n.programId,
            CASE
                WHEN (SELECT COUNT(*) FROM notification_deliveries WHERE notification_id = n.id AND status = 'sent') > 0 THEN 'sent'
                WHEN (SELECT COUNT(*) FROM notification_deliveries WHERE notification_id = n.id AND status = 'expired') > 0 THEN 'expired'
                ELSE n.status
            END as status,
            (SELECT MAX(updatedAt) FROM notification_deliveries WHERE notification_id = n.id AND status = 'sent') as triggeredAt
        FROM notifications n WHERE n.user_id = ? ORDER BY n.notificationTime DESC`, c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not retrieve notifications."))
		}
		return c.JSON(200, rows)
	})

	a.Handle("DELETE", "/api/notifications/past", a.requireAuth, func(c *Ctx) bool {
		_, n, err := a.db.Run(`DELETE FROM notifications WHERE user_id = ? AND notificationTime <= ?`, c.Session.Get("userId"), nowISO())
		if err != nil {
			return c.JSON(500, Obj("error", "Could not clear past notifications."))
		}
		return c.JSON(200, Obj("success", true, "deletedCount", n))
	})

	a.Handle("DELETE", "/api/notifications/:id", a.requireAuth, func(c *Ctx) bool {
		_, n, err := a.db.Run(`DELETE FROM notifications WHERE id = ? AND user_id = ?`, c.Params["id"], c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not delete notification."))
		}
		if n == 0 {
			return c.JSON(404, Obj("error", "Notification not found or unauthorized."))
		}
		return c.JSON(200, Obj("success", true))
	})

	// --- multiview layouts (src/routes/multiview.js) ---
	a.Handle("GET", "/api/multiview/layouts", a.requireAuth, func(c *Ctx) bool {
		rows, err := a.db.All("SELECT id, name, layout_data FROM multiview_layouts WHERE user_id = ?", c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not retrieve layouts."))
		}
		for _, r := range rows {
			v, err := ParseJSON([]byte(JSString(r.Get("layout_data"))))
			if err != nil {
				return c.JSON(500, Obj("error", "Could not retrieve layouts."))
			}
			r.Set("layout_data", v)
		}
		return c.JSON(200, rows)
	})

	a.Handle("POST", "/api/multiview/layouts", a.requireAuth, func(c *Ctx) bool {
		b := c.BodyMap()
		name, data := b.Get("name"), b.Get("layout_data")
		if !Truthy(name) || !Truthy(data) {
			return c.JSON(400, Obj("error", "Layout name and data are required."))
		}
		id, _, err := a.db.Run("INSERT INTO multiview_layouts (user_id, name, layout_data) VALUES (?, ?, ?)", c.Session.Get("userId"), sqlArg(name), JSONStringify(data))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not save layout."))
		}
		return c.JSON(201, Obj("success", true, "id", id, "name", name, "layout_data", data))
	})

	a.Handle("DELETE", "/api/multiview/layouts/:id", a.requireAuth, func(c *Ctx) bool {
		_, n, err := a.db.Run("DELETE FROM multiview_layouts WHERE id = ? AND user_id = ?", c.Params["id"], c.Session.Get("userId"))
		if err != nil {
			return c.JSON(500, Obj("error", "Could not delete layout."))
		}
		if n == 0 {
			return c.JSON(404, Obj("error", "Layout not found or you do not have permission to delete it."))
		}
		return c.JSON(200, Obj("success", true))
	})
}
