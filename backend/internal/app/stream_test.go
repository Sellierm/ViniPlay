package app

import (
	"net/http/httptest"
	"testing"
)

func TestLocalNetworkClient(t *testing.T) {
	const gateway = "172.19.0.1"
	tests := []struct {
		name, trust, peer, xff string
		wantIP                 string
		wantLocal              bool
	}{
		{"direct LAN client", gateway, "192.168.1.5", "", "192.168.1.5", true},
		{"direct remote client", gateway, "100.64.0.9", "", "100.64.0.9", false},
		{"direct remote client forging a LAN address", gateway, "100.64.0.9", "192.168.1.5", "100.64.0.9", false},
		{"LAN client through the trusted proxy", gateway, gateway, "192.168.1.5", "192.168.1.5", true},
		{"remote client through the trusted proxy", gateway, gateway, "203.0.113.9", "203.0.113.9", false},
		{"remote client forging a hop before the trusted proxy", gateway, gateway, "192.168.1.5, 203.0.113.9", "203.0.113.9", false},
		{"remote client through a local proxy that is not trusted", "", "127.0.0.1", "203.0.113.9", "127.0.0.1", false},
		{"local client without a proxy", "", "127.0.0.1", "", "127.0.0.1", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/stream", nil)
			r.RemoteAddr = tc.peer + ":1234"
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			ip, local := localNetworkClient(parseTrustProxy(tc.trust), r)
			if ip != tc.wantIP || local != tc.wantLocal {
				t.Fatalf("got (%s, %v), want (%s, %v)", ip, local, tc.wantIP, tc.wantLocal)
			}
		})
	}
}
