// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package webtc

import "testing"

func TestParseWHEPURL(t *testing.T) {
	cases := []struct {
		src      string
		endpoint string
		pathName string
		auth     string
		wantErr  bool
	}{
		{
			src:      "webrtc://user:pass@example.test:8443/whep?path=live/cam1",
			endpoint: "webrtc://example.test:8443/whep",
			pathName: "live/cam1",
			auth:     "user:pass",
		},
		{
			// Root path falls back to the default WHEP endpoint.
			src:      "webrtc://example.test/?path=live/cam1",
			endpoint: "webrtc://example.test/whep",
			pathName: "live/cam1",
		},
		{
			// No path query is rejected.
			src:     "webrtc://example.test/whep",
			wantErr: true,
		},
	}
	for _, c := range cases {
		ep, pn, auth, err := parseWHEPURL(c.src)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseWHEPURL(%q) = no error, want error", c.src)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseWHEPURL(%q) error: %v", c.src, err)
			continue
		}
		if ep != c.endpoint || pn != c.pathName || auth != c.auth {
			t.Errorf("parseWHEPURL(%q) = (%q, %q, %q), want (%q, %q, %q)",
				c.src, ep, pn, auth, c.endpoint, c.pathName, c.auth)
		}
	}
}
