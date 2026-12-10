package app

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

var (
	collatorMu sync.Mutex
	collator   = collate.New(language.Und)
)

// localeCompare approximates String#localeCompare (ICU root collation).
func localeCompare(a, b string) int {
	collatorMu.Lock()
	defer collatorMu.Unlock()
	return collator.CompareString(a, b)
}

func sortLocale(list []string) {
	sort.SliceStable(list, func(i, j int) bool { return localeCompare(list[i], list[j]) < 0 })
}

// xtreamClient mirrors xtreamClient.js (axios with a 60s timeout).
type xtreamClient struct {
	baseURL, username, password, userAgent string
	http                                   *http.Client
}

func newXtreamClient(baseURL, username, password, userAgent string) (*xtreamClient, error) {
	if baseURL == "" {
		return nil, errors.New("[XC Client Constructor] Invalid or missing baseUrl provided.")
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		log.Printf("[XC Client Constructor] Failed to parse baseUrl %q", baseURL)
		return nil, fmt.Errorf("[XC Client Constructor] Invalid baseUrl format: %q. Please provide a valid URL (e.g., http://example.com:8080).", baseURL)
	}
	if userAgent == "" {
		userAgent = "Xtream-JS-Client"
	}
	return &xtreamClient{baseURL: u.Scheme + "://" + u.Host, username: username, password: password, userAgent: userAgent,
		http: &http.Client{Timeout: 60 * time.Second}}, nil
}

// axiosEncode mirrors axios' default params serializer.
func axiosEncode(s string) string {
	e := encodeURIComponent(s)
	r := strings.NewReplacer("%3A", ":", "%24", "$", "%2C", ",", "%20", "+", "%5B", "[", "%5D", "]")
	return r.Replace(e)
}

func (x *xtreamClient) request(action string, extra ...[2]string) (any, error) {
	q := []string{"username=" + axiosEncode(x.username), "password=" + axiosEncode(x.password), "action=" + axiosEncode(action)}
	for _, p := range extra {
		q = append(q, p[0]+"="+axiosEncode(p[1]))
	}
	fail := func(err error) (any, error) {
		msg := fmt.Sprintf("[XC Client] Error in action '%s': %s", action, err.Error())
		log.Println(msg)
		return nil, errors.New(msg)
	}
	req, err := http.NewRequest("GET", x.baseURL+"/player_api.php?"+strings.Join(q, "&"), nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", x.userAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := x.http.Do(req)
	if err != nil {
		if errors.Is(err, http.ErrHandlerTimeout) || strings.Contains(err.Error(), "Timeout") {
			return fail(errors.New("timeout of 60000ms exceeded"))
		}
		return fail(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fail(fmt.Errorf("Request failed with status code %d", resp.StatusCode))
	}
	var data any = string(body)
	if v, err := ParseJSON(body); err == nil {
		data = v
	}
	if !Truthy(data) {
		return fail(errors.New("Empty response from provider"))
	}
	return data, nil
}

func (x *xtreamClient) categoryNames(action string) ([]string, error) {
	data, err := x.request(action)
	if err != nil {
		return nil, err
	}
	var out []string
	if list, ok := data.([]any); ok {
		for _, c := range list {
			if co, ok := c.(OM); ok && Truthy(co.Get("category_name")) {
				out = append(out, jsTrim(JSString(co.Get("category_name"))))
			}
		}
	}
	return out, nil
}

// categorizedCategories mirrors getCategorizedCategories().
func (x *xtreamClient) categorizedCategories() OM {
	kinds := []struct{ key, action, label string }{
		{"live", "get_live_categories", "Live"}, {"movie", "get_vod_categories", "VOD"}, {"series", "get_series_categories", "Series"},
	}
	results := make([][]string, len(kinds))
	var wg sync.WaitGroup
	for i, k := range kinds {
		wg.Add(1)
		go func(i int, action, label string) {
			defer wg.Done()
			names, err := x.categoryNames(action)
			if err != nil {
				log.Printf("[XC Client] %s categories error: %v", label, err)
			}
			results[i] = names
		}(i, k.action, k.label)
	}
	wg.Wait()
	out := OM{}
	for i, k := range kinds {
		seen := map[string]bool{}
		list := []any{}
		var uniq []string
		for _, n := range results[i] {
			if !seen[n] {
				seen[n] = true
				uniq = append(uniq, n)
			}
		}
		sortLocale(uniq)
		for _, n := range uniq {
			list = append(list, n)
		}
		out.Set(k.key, list)
	}
	return out
}
