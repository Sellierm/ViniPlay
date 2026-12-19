package app

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

var userSpecificKeys = map[string]bool{"favorites": true, "playerDimensions": true, "programDetailsDimensions": true, "recordingPlayerDimensions": true,
	"recentChannels": true, "multiviewLayouts": true, "channelColumnWidth": true, "deviceSettings": true}

// permissionsSignature mirrors the 32-bit string hash of /api/config.
func permissionsSignature(allowed OM) string {
	var h int32
	for _, u := range utf16.Encode([]rune(JSONStringify(allowed))) {
		h = (h << 5) - h + int32(u)
	}
	return fmt.Sprintf("v1_%d", h)
}

// allowedSourcesFor returns the user's allowed_sources map, or nil for full access.
func (a *App) allowedSourcesFor(c *Ctx) OM {
	user, err := a.db.Get("SELECT id, allowed_sources, username, isAdmin FROM users WHERE id = ?", sqlArg(c.Session.Get("userId")))
	if err != nil {
		log.Printf("[API] Error fetching user permissions: %v", err)
		return nil
	}
	if user == nil {
		return nil
	}
	log.Printf("[DEBUG_API_CONFIG] Fetching config for UserID: %s (Session: %s)", JSString(c.Session.Get("userId")), c.Session.ID)
	if Truthy(user.Get("isAdmin")) || Truthy(c.Session.Get("isAdmin")) || LooseEq(user.Get("id"), int64(1)) && Int64(user.Get("id")) == 1 || Int64(c.Session.Get("userId")) == 1 && isNumber(c.Session.Get("userId")) {
		log.Printf("[DEBUG_API_CONFIG] User '%s' is admin (full source access).", JSString(user.Get("username")))
		return nil
	}
	if Truthy(user.Get("allowed_sources")) {
		v, err := ParseJSON([]byte(JSString(user.Get("allowed_sources"))))
		if o, ok := v.(OM); err == nil && ok && len(o) > 0 {
			log.Printf("[DEBUG_API_CONFIG] DB allowed_sources for user '%s': %s", JSString(user.Get("username")), JSONStringifyIndent(o))
			return o
		}
		return nil
	}
	log.Printf("[DEBUG_API_CONFIG] No allowed_sources found for user '%s' (admin/full access).", JSString(user.Get("username")))
	return nil
}

func isNumber(v any) bool {
	_, ok := JSNumberStrict(v)
	return ok
}

// JSNumberStrict accepts only numeric values (not strings).
func JSNumberStrict(v any) (float64, bool) {
	switch v.(type) {
	case int, int64, float64:
		return JSNumber(v)
	}
	if n, ok := v.(interface{ Float64() (float64, error) }); ok {
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// filterM3UForUser keeps the channels allowed by allowed_sources (sources, groups, exclusions).
func filterM3UForUser(raw string, allowed OM) string {
	lines := strings.Split(raw, "\n")
	var out []string
	if len(lines) > 0 && strings.HasPrefix(lines[0], "#EXTM3U") {
		out = append(out, lines[0])
	}
	cur := ""
	for _, l := range lines {
		line := jsTrim(l)
		if strings.HasPrefix(line, "#EXTINF:") {
			cur = line
			ok := false
			if full, has := match1(reTvgID, line); has {
				if us := strings.IndexByte(full, '_'); us != -1 {
					perms, _ := allowed.Get(full[:us]).(OM)
					if perms != nil && Truthy(perms.Get("allowed")) {
						ok = true
						groups, isArr := perms.Get("groups").([]any)
						allLive := !isArr || len(groups) == 0
						if perms.Has("allLiveGroups") && perms.Get("allLiveGroups") != Undefined {
							allLive = Truthy(perms.Get("allLiveGroups"))
						}
						if !allLive {
							group := "Uncategorized"
							if g, has := match1(reGroupTitle, line); has {
								group = g
							}
							found := false
							for _, x := range groups {
								if x == group {
									found = true
								}
							}
							if !found {
								ok = false
							}
						}
						if ex, isArr := perms.Get("excludedChannels").([]any); ok && isArr {
							for _, x := range ex {
								if x == full {
									ok = false
								}
							}
						}
					}
				}
			}
			if !ok {
				cur = ""
			}
		} else if strings.HasPrefix(line, "http") || (strings.HasPrefix(line, "/") && !strings.HasPrefix(line, "//")) {
			if cur != "" {
				out = append(out, cur, line)
			}
			cur = ""
		}
	}
	return strings.Join(out, "\n")
}

func (a *App) registerSettingsRoutes() {
	a.Handle("GET", "/api/config", a.requireAuth, func(c *Ctx) bool {
		settings := a.getSettings()
		allowed := a.allowedSourcesFor(c)
		username := JSString(getUSession(c.Session, "username"))
		us, usErr := a.userSettings(sqlArg(c.Session.Get("userId")))
		var merged OM
		etag := ""
		gzipOK := acceptsGzip(c.R)
		if usErr == nil {
			merged = mergeSettings(settings, us)
			sig := "default"
			if allowed != nil {
				sig = permissionsSignature(allowed)
			}
			merged.Set("userPermissionsSignature", sig)
			etag = configETag([]string{a.cfg.LiveChannelsM3UPath, a.cfg.LiveEPGJSONPath, a.cfg.VodMoviesJSONPath, a.cfg.VodSeriesJSONPath}, merged, allowed)
			c.W.Header().Set("ETag", etag)
			if etagMatches(c.R.Header.Get("If-None-Match"), etag) {
				log.Printf("[API] Config unchanged for user %s (ETag %s): 304.", username, etag)
				return c.NoContent(304)
			}
			if gz := a.configCache.get(etag); gz != nil && gzipOK {
				log.Printf("[API] Serving cached config for user %s (ETag %s, %d bytes gzipped).", username, etag, len(gz))
				return c.sendGzippedJSON(200, gz)
			}
		}
		config := Obj("m3uContent", nil, "epgContent", nil, "settings", settings, "vodMovies", []any{}, "vodSeries", []any{})
		if data, err := os.ReadFile(a.cfg.LiveChannelsM3UPath); err == nil {
			if allowed != nil {
				config.Set("m3uContent", filterM3UForUser(string(data), allowed))
				log.Printf("[API] Loaded and FILTERED M3U content for user %s.", username)
			} else {
				config.Set("m3uContent", string(data))
				log.Printf("[API] Loaded M3U content from %s.", a.cfg.LiveChannelsM3UPath)
			}
		} else {
			log.Printf("[API] No merged M3U file found at %s.", a.cfg.LiveChannelsM3UPath)
		}
		if data, err := os.ReadFile(a.cfg.LiveEPGJSONPath); err == nil {
			v, perr := ParseJSON(data)
			if perr != nil {
				log.Printf("[API] Error parsing merged EPG JSON from %s: %v", a.cfg.LiveEPGJSONPath, perr)
				config.Set("epgContent", OM{})
			} else if full, ok := v.(OM); ok && allowed != nil {
				filtered := OM{}
				for _, kv := range full {
					if us := strings.IndexByte(kv.K, '_'); us != -1 {
						if perms, _ := allowed.Get(kv.K[:us]).(OM); perms != nil && Truthy(perms.Get("allowed")) {
							filtered = append(filtered, kv)
						}
					}
				}
				config.Set("epgContent", filtered)
				log.Printf("[API] Loaded and FILTERED EPG content for user %s.", username)
			} else {
				config.Set("epgContent", v)
				log.Printf("[API] Loaded EPG content from %s.", a.cfg.LiveEPGJSONPath)
			}
		} else {
			log.Printf("[API] No merged EPG JSON file found at %s.", a.cfg.LiveEPGJSONPath)
		}
		for key, p := range map[string]string{"vodMovies": a.cfg.VodMoviesJSONPath, "vodSeries": a.cfg.VodSeriesJSONPath} {
			if data, err := os.ReadFile(p); err == nil {
				if v, err := ParseJSON(data); err == nil {
					config.Set(key, v)
				}
			}
		}
		if usErr != nil {
			log.Printf("[API] Error fetching user settings: %v", usErr)
			return c.JSON(200, config)
		}
		log.Printf("[API] Merged user settings for user ID: %s", JSString(c.Session.Get("userId")))
		config.Set("settings", merged)
		log.Printf("[API] Serving config with permissions signature: %s", JSString(merged.Get("userPermissionsSignature")))
		if !gzipOK {
			return c.JSON(200, config)
		}
		b, err := marshalNoEscape(config)
		if err != nil {
			return c.JSON(200, config)
		}
		gz := gzipBytes(b)
		a.configCache.put(etag, gz)
		return c.sendGzippedJSON(200, gz)
	})

	a.Handle("POST", "/api/save/settings", a.requireAuth, func(c *Ctx) bool {
		log.Println("[API] Received request to /api/save/settings.")
		cur := a.getSettings()
		oldTZ := cur.Get("timezoneOffset")
		oldStore, oldSmart := cur.Get("storeLogosInternally") != false, cur.Get("smartLogoMatching") != false
		upd := mergeSettings(cur, OM{})
		if body, ok := c.Body.(OM); ok {
			for _, kv := range jsObjectOrder(body) {
				if userSpecificKeys[kv.K] {
					log.Printf("[SETTINGS_SAVE] Attempted to save user-specific key %q to global settings. This is ignored.", kv.K)
					continue
				}
				upd.Set(kv.K, kv.V)
			}
		}
		newStore, newSmart := upd.Get("storeLogosInternally") != false, upd.Get("smartLogoMatching") != false
		logoChanged := newStore != oldStore || newSmart != oldSmart
		if logoChanged {
			upd.Set("sourcesLastUpdated", nowISO())
		}
		a.saveSettings(upd)
		if !jsStrictEq(upd.Get("timezoneOffset"), oldTZ) {
			log.Println("[API] Timezone setting changed, re-processing sources.")
			s := a.processAndMergeSources(nil)
			if a.writeSettingsFile(s) == nil {
				a.notifyClientsSourcesUpdated("timezone")
			}
		} else if logoChanged {
			log.Printf("[API] Logo settings changed (storeLogosInternally=%v, smartLogoMatching=%v). Updating M3U logos...", newStore, newSmart)
			a.ensureChannelLogosSeededFromM3U()
			a.applySmartLogoMatchesInDB()
			a.rewriteLiveM3ULogosFromStore(nil)
			if newStore && !oldStore {
				go a.syncChannelLogos(false, c.Session.Get("userId"), nil)
			}
		}
		return c.JSON(200, Obj("success", true, "message", "Settings saved.", "settings", a.getSettings()))
	})

	a.Handle("GET", "/api/settings/export", a.requireAdmin, func(c *Ctx) bool {
		if !fileExists(a.cfg.SettingsPath) {
			return c.JSON(404, Obj("error", "Settings file not found."))
		}
		c.W.Header().Set("Content-Disposition", `attachment; filename="viniplay-settings-backup.json"`)
		c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
		a.serveStatic(c.W, c.R, a.cfg.SettingsPath, false)
		return false
	})

	a.Handle("POST", "/api/settings/import", a.requireAdmin, func(c *Ctx) bool {
		tmp := filepath.Join(a.cfg.DataDir, "settings.tmp.json")
		if c.R.MultipartForm == nil {
			if err := c.R.ParseMultipartForm(32 << 20); err != nil {
				return c.JSON(400, Obj("error", "No settings file was uploaded."))
			}
		}
		files := c.R.MultipartForm.File["settingsFile"]
		if len(files) == 0 {
			return c.JSON(400, Obj("error", "No settings file was uploaded."))
		}
		if files[0].Header.Get("Content-Type") != "application/json" {
			return c.Send(500, "Error: Invalid file type. Only JSON is allowed.")
		}
		f, err := files[0].Open()
		if err != nil {
			return c.JSON(400, Obj("error", "No settings file was uploaded."))
		}
		data, _ := io.ReadAll(f)
		f.Close()
		_ = os.WriteFile(tmp, data, 0o644)
		if _, err := ParseJSON(data); err != nil {
			log.Printf("[SETTINGS_IMPORT] Error processing imported settings file: %v", err)
			_ = os.Remove(tmp)
			return c.JSON(400, Obj("error", "Invalid settings file. Error: "+err.Error()))
		}
		if err := os.Rename(tmp, a.cfg.SettingsPath); err != nil {
			_ = os.Remove(tmp)
			return c.JSON(400, Obj("error", "Invalid settings file. Error: "+err.Error()))
		}
		a.settingsMu.Lock()
		a.settingsValidatedOnce = false
		a.settingsMu.Unlock()
		log.Println("[SETTINGS_IMPORT] Settings file imported successfully. App will now use new settings.")
		return c.JSON(200, Obj("success", true, "message", "Settings imported. The application will use them on next load."))
	})
}

// jsStrictEq mirrors === for JSON values (numbers compared by value).
func jsStrictEq(a, b any) bool {
	fa, oka := JSNumberStrict(a)
	fb, okb := JSNumberStrict(b)
	if oka || okb {
		return oka && okb && fa == fb
	}
	switch a.(type) {
	case OM, []any:
		return false
	}
	return a == b
}

func encodeUTF16(r []rune) []uint16 { return utf16.Encode(r) }
