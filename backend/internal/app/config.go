// Package app is the Go implementation of the ViniPlay server.
// It mirrors the HTTP API of the original Node.js server (src/), so the web
// frontend and the Android app keep working unchanged.
package app

import (
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Config holds environment-derived settings and data paths.
type Config struct {
	DataDir, DvrDir, LogsDir, SourcesDir, RawCacheDir, ImageCacheDir, LogosDir, PublicDir                           string
	DBPath, VapidKeysPath, LiveChannelsM3UPath, LiveEPGJSONPath, VodMoviesJSONPath, VodSeriesJSONPath, SettingsPath string
	AppRoot                                                                                                         string

	ListenAddr string

	IframeEmbedding bool
	FrameAncestors  string
	CookieSameSite  string // strict | lax | none
	NodeEnvProd     bool
	TrustProxy      trustProxy

	JellyfinSSOEnabled, JellyfinSSOAutoCreate, JellyfinSSOAutoCreateDvr bool
	JellyfinSSOURL, JellyfinSSOOrigin                                   string
	JellyfinSSOUserMap                                                  map[string]string

	SessionSecretEnv string
}

var envFlagRe = regexp.MustCompile(`(?i)^(1|true|yes|on)$`)

func envFlag(name string) bool { return envFlagRe.MatchString(strings.TrimSpace(os.Getenv(name))) }

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// LoadConfig reads the environment like src/config.js and creates the data directories.
func LoadConfig() *Config {
	root := envOr("VINIPLAY_APP_ROOT", "/usr/src/app")
	data := envOr("VINIPLAY_DATA_DIR", "/data")
	c := &Config{
		AppRoot:                  root,
		DataDir:                  data,
		DvrDir:                   envOr("VINIPLAY_DVR_DIR", "/dvr"),
		LogsDir:                  filepath.Join(data, "logs"),
		SourcesDir:               filepath.Join(data, "sources"),
		ImageCacheDir:            filepath.Join(data, "image_cache"),
		LogosDir:                 filepath.Join(data, "logos"),
		PublicDir:                envOr("VINIPLAY_PUBLIC_DIR", filepath.Join(root, "public")),
		DBPath:                   filepath.Join(data, "viniplay.db"),
		VapidKeysPath:            filepath.Join(data, "vapid.json"),
		LiveChannelsM3UPath:      filepath.Join(data, "live_channels.m3u"),
		LiveEPGJSONPath:          filepath.Join(data, "epg.json"),
		VodMoviesJSONPath:        filepath.Join(data, "vod_movies.json"),
		VodSeriesJSONPath:        filepath.Join(data, "vod_series.json"),
		SettingsPath:             filepath.Join(data, "settings.json"),
		ListenAddr:               envOr("VINIPLAY_LISTEN", ":8998"),
		IframeEmbedding:          envFlag("IFRAME_EMBEDDING"),
		FrameAncestors:           strings.TrimSpace(os.Getenv("FRAME_ANCESTORS")),
		NodeEnvProd:              os.Getenv("NODE_ENV") == "production",
		JellyfinSSOEnabled:       envFlag("JELLYFIN_SSO_ENABLED"),
		JellyfinSSOURL:           strings.TrimRight(strings.TrimSpace(os.Getenv("JELLYFIN_SSO_URL")), "/"),
		JellyfinSSOOrigin:        strings.TrimRight(strings.TrimSpace(os.Getenv("JELLYFIN_SSO_ORIGIN")), "/"),
		JellyfinSSOAutoCreate:    envFlag("JELLYFIN_SSO_AUTO_CREATE"),
		JellyfinSSOAutoCreateDvr: envFlag("JELLYFIN_SSO_AUTO_CREATE_DVR"),
		JellyfinSSOUserMap:       map[string]string{},
		SessionSecretEnv:         os.Getenv("SESSION_SECRET"),
	}
	c.RawCacheDir = filepath.Join(c.SourcesDir, "raw_cache")
	for _, pair := range strings.Split(os.Getenv("JELLYFIN_SSO_USER_MAP"), ",") {
		parts := strings.Split(pair, ":")
		if len(parts) != 2 {
			continue
		}
		jf, vp := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if jf != "" && vp != "" {
			c.JellyfinSSOUserMap[strings.ToLower(jf)] = vp
		}
	}
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("COOKIE_SAMESITE")))
	switch raw {
	case "strict", "lax", "none":
		c.CookieSameSite = raw
	default:
		if raw != "" {
			log.Printf("[SECURITY] Ignoring invalid COOKIE_SAMESITE value %q.", raw)
		}
		if c.IframeEmbedding {
			c.CookieSameSite = "none"
		} else {
			c.CookieSameSite = "strict"
		}
	}
	c.TrustProxy = parseTrustProxy(os.Getenv("TRUST_PROXY"))

	log.Printf("[INIT] Application starting. Data directory: %s, Public directory: %s", c.DataDir, c.PublicDir)
	for _, d := range []string{c.DataDir, c.PublicDir, c.SourcesDir, c.DvrDir, c.RawCacheDir, c.LogsDir, c.ImageCacheDir, c.LogosDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Fatalf("[INIT] FATAL: Failed to create necessary directories: %v", err)
		}
	}
	log.Printf("[INIT] All required directories checked/created.")
	return c
}

// JellyfinSSOReady mirrors jellyfinSsoReady() in src/routes/auth.js.
func (c *Config) JellyfinSSOReady() bool {
	return c.JellyfinSSOEnabled && regexp.MustCompile(`^https?://`).MatchString(c.JellyfinSSOURL) &&
		regexp.MustCompile(`^https://[^/]+$`).MatchString(c.JellyfinSSOOrigin)
}
