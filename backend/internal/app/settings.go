package app

import (
	_ "embed"
	"log"
	"os"
	"sync"
)

// settings_defaults.json is extracted verbatim from getSettings() in src/settings.js.
//
//go:embed settings_defaults.json
var defaultSettingsJSON []byte

var validFFmpegLogLevels = map[string]bool{"debug": true, "verbose": true, "info": true, "warning": true, "error": true}

// logoSettings mirrors cachedLogoSettings in src/settings.js.
type logoSettings struct {
	mu                   sync.RWMutex
	storeLogosInternally bool
	smartLogoMatching    bool
}

func (l *logoSettings) set(s OM) {
	l.mu.Lock()
	l.storeLogosInternally = s.Get("storeLogosInternally") != false
	l.smartLogoMatching = s.Get("smartLogoMatching") != false
	l.mu.Unlock()
}

func (l *logoSettings) get() (store, smart bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.storeLogosInternally, l.smartLogoMatching
}

func defaultSettings() OM {
	v, err := ParseJSON(defaultSettingsJSON)
	if err != nil {
		panic(err)
	}
	return v.(OM)
}

// typeError is raised where the JavaScript code would throw a TypeError.
type typeError string

func mustArr(v any) []any {
	a, ok := v.([]any)
	if !ok {
		panic(typeError("not an array"))
	}
	return a
}

func mustObj(v any) OM {
	o, ok := v.(OM)
	if !ok {
		panic(typeError("not an object"))
	}
	return o
}

func findByID(list []any, id any) OM {
	for _, e := range list {
		if e == nil {
			panic(typeError("cannot read properties of null (reading 'id')"))
		}
		if o, ok := e.(OM); ok && o.Get("id") == id {
			return o
		}
	}
	return nil
}

func includes(v any, sub string) bool {
	s, ok := v.(string)
	if !ok {
		panic(typeError("includes is not a function"))
	}
	return len(sub) == 0 || (len(s) >= len(sub) && contains(s, sub))
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// getSettings mirrors src/settings.js getSettings(): defaults, migrations and validation.
func (a *App) getSettings() (result OM) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	defaults := defaultSettings()
	data, err := os.ReadFile(a.cfg.SettingsPath)
	if os.IsNotExist(err) {
		log.Println("[SETTINGS] settings.json not found, creating default settings.")
		_ = os.WriteFile(a.cfg.SettingsPath, []byte(JSONStringifyIndent(defaults)), 0o644)
		return defaults
	}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(typeError); !ok {
				panic(r)
			}
			log.Printf("[SETTINGS] Could not parse settings.json, returning default. Error: %v", r)
			result = defaultSettings()
		}
	}()
	parsed, err := ParseJSON(data)
	if err != nil {
		panic(typeError(err.Error()))
	}
	settings := mustObj(parsed)
	needsSave := false

	streamProfiles := mustArr(settings.Get("streamProfiles"))
	for _, d := range mustArr(defaults.Get("streamProfiles")) {
		def := d.(OM)
		existing := findByID(streamProfiles, def.Get("id"))
		if existing == nil {
			log.Printf("[SETTINGS_MIGRATE] Adding missing stream profile: %s", JSString(def.Get("name")))
			streamProfiles = append(streamProfiles, def)
			settings.Set("streamProfiles", streamProfiles)
			needsSave = true
		} else if Truthy(existing.Get("isDefault")) && existing.Get("command") != def.Get("command") {
			log.Printf("[SETTINGS_MIGRATE] Updating outdated default stream profile command for: %s", JSString(def.Get("name")))
			existing.Set("command", def.Get("command"))
			needsSave = true
		}
	}

	if !Truthy(settings.Get("dvr")) {
		log.Println("[SETTINGS_MIGRATE] Initializing DVR settings block.")
		settings.Set("dvr", defaults.Get("dvr"))
		needsSave = true
	} else {
		dvr := mustObj(settings.Get("dvr"))
		recs := mustArr(dvr.Get("recordingProfiles"))
		for _, d := range mustArr(mustObj(defaults.Get("dvr")).Get("recordingProfiles")) {
			def := d.(OM)
			existing := findByID(recs, def.Get("id"))
			if existing == nil {
				log.Printf("[SETTINGS_MIGRATE] Adding missing DVR recording profile: %s", JSString(def.Get("name")))
				recs = append(recs, def)
				dvr.Set("recordingProfiles", recs)
				needsSave = true
			} else if Truthy(existing.Get("isDefault")) || !includes(existing.Get("command"), "-reconnect_on_network_error 1") {
				if existing.Get("command") != def.Get("command") {
					log.Printf("[SETTINGS_MIGRATE] Updating outdated DVR profile command with resilient flags for: %s", JSString(def.Get("name")))
					existing.Set("command", def.Get("command"))
					needsSave = true
				}
			}
		}
	}

	if !Truthy(settings.Get("castProfiles")) {
		log.Println("[SETTINGS_MIGRATE] Initializing Cast profiles block.")
		settings.Set("castProfiles", defaults.Get("castProfiles"))
		needsSave = true
	} else {
		casts := mustArr(settings.Get("castProfiles"))
		for _, d := range mustArr(defaults.Get("castProfiles")) {
			def := d.(OM)
			existing := findByID(casts, def.Get("id"))
			if existing == nil {
				log.Printf("[SETTINGS_MIGRATE] Adding missing Cast profile: %s", JSString(def.Get("name")))
				casts = append(casts, def)
				settings.Set("castProfiles", casts)
				needsSave = true
			} else if Truthy(existing.Get("isDefault")) && existing.Get("command") != def.Get("command") {
				log.Printf("[SETTINGS_MIGRATE] Updating outdated default Cast profile command for: %s", JSString(def.Get("name")))
				existing.Set("command", def.Get("command"))
				needsSave = true
			}
		}
	}

	if !Truthy(settings.Get("activeCastProfileId")) {
		settings.Set("activeCastProfileId", defaults.Get("activeCastProfileId"))
		needsSave = true
	}
	for _, key := range []string{"playerLogLevel", "dvrLogLevel"} {
		v := settings.Get(key)
		if !Truthy(v) {
			log.Printf("[SETTINGS_MIGRATE] Initializing missing %s setting to %s.", key, JSString(defaults.Get(key)))
			settings.Set(key, defaults.Get(key))
			needsSave = true
		} else if s, ok := v.(string); !ok || !validFFmpegLogLevels[s] {
			log.Printf("[SETTINGS_MIGRATE_ERROR] %s setting: %s is invalid, set to default: %s.", key, JSString(v), JSString(defaults.Get(key)))
			settings.Set(key, defaults.Get(key))
			needsSave = true
		}
	}
	if !Truthy(settings.Get("logs")) {
		log.Println("[SETTINGS_MIGRATE] Initializing missing logs settings block.")
		settings.Set("logs", defaults.Get("logs"))
		needsSave = true
	} else if logs, ok := settings.Get("logs").(OM); ok {
		defLogs := defaults.Get("logs").(OM)
		for _, k := range []string{"maxFiles", "maxFileSizeBytes", "autoDeleteDays"} {
			if !logs.Has(k) {
				log.Printf("[SETTINGS_MIGRATE] Adding missing logs.%s setting.", k)
				logs.Set(k, defLogs.Get(k))
				needsSave = true
			}
		}
		settings.Set("logs", logs)
	}
	for _, k := range []string{"clientTelemetryEnabled", "storeLogosInternally", "smartLogoMatching"} {
		if !settings.Has(k) {
			log.Printf("[SETTINGS_MIGRATE] Adding missing %s setting.", k)
			settings.Set(k, defaults.Get(k))
			needsSave = true
		}
	}

	allValid := true
	for _, kv := range defaults {
		if !settings.Has(kv.K) {
			log.Printf("[SETTINGS_MIGRATE_ERROR] Expected setting %s is missing. server.js:getSettings() needs updating.", kv.K)
			allValid = false
		}
	}
	if allValid {
		if !a.settingsValidatedOnce || needsSave {
			log.Println("[SETTINGS_MIGRATE] Settings are all valid.")
			a.settingsValidatedOnce = true
		}
		if needsSave {
			log.Println("[SETTINGS_MIGRATE] Saving updated settings file after migration.")
			_ = os.WriteFile(a.cfg.SettingsPath, []byte(JSONStringifyIndent(settings)), 0o644)
		}
	} else {
		log.Println("[SETTINGS_MIGRATE_ERROR] Settings are not all valid.")
	}
	a.logoSettings.set(settings)
	return settings
}

// saveSettings mirrors src/settings.js saveSettings(): write, refresh caches, reschedule refreshes.
func (a *App) saveSettings(settings OM) {
	a.logoSettings.set(settings)
	a.settingsMu.Lock()
	err := os.WriteFile(a.cfg.SettingsPath, []byte(JSONStringifyIndent(settings)), 0o644)
	a.settingsMu.Unlock()
	if err != nil {
		log.Printf("[SETTINGS] Error saving settings: %v", err)
		return
	}
	log.Println("[SETTINGS] Settings saved successfully.")
	if a.onSettingsSaved != nil {
		a.onSettingsSaved()
	}
}

// writeSettingsFile writes settings.json without side effects (fs.writeFileSync in the JS code).
func (a *App) writeSettingsFile(settings OM) error {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	return os.WriteFile(a.cfg.SettingsPath, []byte(JSONStringifyIndent(settings)), 0o644)
}

// userSettings returns the per-user overrides (JSON-decoded values).
func (a *App) userSettings(userID any) (OM, error) {
	rows, err := a.db.All("SELECT key, value FROM user_settings WHERE user_id = ?", userID)
	if err != nil {
		return nil, err
	}
	out := OM{}
	for _, r := range rows {
		raw := JSString(r.Get("value"))
		if v, err := ParseJSON([]byte(raw)); err == nil {
			out.Set(JSString(r.Get("key")), v)
		} else {
			out.Set(JSString(r.Get("key")), r.Get("value"))
		}
	}
	return out, nil
}

// mergeSettings mirrors `{ ...a, ...b }`.
func mergeSettings(base, over OM) OM {
	out := make(OM, len(base))
	copy(out, base)
	for _, kv := range over {
		out.Set(kv.K, kv.V)
	}
	return out
}
