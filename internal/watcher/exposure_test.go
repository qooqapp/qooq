package watcher

import (
	"strings"
	"testing"
)

func TestCheckAuthExposure(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		token   string
		extra   []string
		refused bool
	}{
		{"loopback, no token", "127.0.0.1", "", nil, false},
		{"localhost, no token", "localhost", "", nil, false},
		{"ipv6 loopback, no token", "::1", "", nil, false},
		{"0.0.0.0, no token", "0.0.0.0", "", nil, true},
		{"empty host (every interface), no token", "", "", nil, true},
		{"0.0.0.0 with a token", "0.0.0.0", "s3cret", nil, false},
		{"allowlist without a token", "127.0.0.1", "", []string{"qooq.lan:7778"}, true},
		{"allowlist with a token", "127.0.0.1", "s3cret", []string{"qooq.lan:7778"}, false},
	}
	for _, c := range cases {
		err := checkAuthExposure(c.host, c.token, c.extra)
		if (err != nil) != c.refused {
			t.Errorf("%s: err = %v, want refused=%v", c.name, err, c.refused)
			continue
		}
		if err != nil && !strings.Contains(err.Error(), "QOOQ_WATCHER_HTTP_TOKEN") {
			t.Errorf("%s: refusal does not say how to set the token: %v", c.name, err)
		}
	}
}
