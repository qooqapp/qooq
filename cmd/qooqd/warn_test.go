package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsLoopbackListen(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:7777":     true,
		"localhost:7777":     true,
		"[::1]:7777":         true,
		"127.0.0.5:7777":     true, // the whole 127/8 block is loopback
		"0.0.0.0:7777":       false,
		":7777":              false, // every interface, the case worth catching
		"[::]:7777":          false,
		"192.168.0.5:77":     false,
		"qooq.internal:7777": false,
		"garbage":            true, // unparseable: the listener reports the real error
	}
	for addr, want := range cases {
		if got := isLoopbackListen(addr); got != want {
			t.Errorf("isLoopbackListen(%q) = %v, want %v", addr, got, want)
		}
	}
}

// TestCheckAuthExposure is the startup rule: no token is only allowed when
// nothing but this machine can reach the API.
func TestCheckAuthExposure(t *testing.T) {
	cases := []struct {
		name       string
		listen     string
		token      string
		extraHosts []string
		refused    bool
	}{
		{"loopback, no token: starts", "127.0.0.1:7777", "", nil, false},
		{"localhost, no token: starts", "localhost:7777", "", nil, false},
		{"0.0.0.0, no token: refused", "0.0.0.0:7777", "", nil, true},
		{"every interface, no token: refused", ":7777", "", nil, true},
		{"LAN address, no token: refused", "203.0.113.5:7777", "", nil, true},
		{"0.0.0.0 with a token: starts", "0.0.0.0:7777", "s3cret", nil, false},
		{"allowlist without a token: refused", "127.0.0.1:7777", "", []string{"qooq.lan:7777"}, true},
		{"allowlist with a token: starts", "0.0.0.0:7777", "s3cret", []string{"qooq.lan:7777"}, false},
	}
	for _, c := range cases {
		err := checkAuthExposure(c.listen, c.token, c.extraHosts)
		if (err != nil) != c.refused {
			t.Errorf("%s: err = %v, want refused=%v", c.name, err, c.refused)
			continue
		}
		if err == nil {
			continue
		}
		// The refusal has to say how to get out of it.
		if !strings.Contains(err.Error(), "QOOQ_TOKEN") {
			t.Errorf("%s: refusal does not name QOOQ_TOKEN: %v", c.name, err)
		}
		// It used to claim remote requests would be refused by the Host
		// guard; that is only true for browsers, so it must not come back.
		if strings.Contains(err.Error(), "will be refused") {
			t.Errorf("%s: message repeats the old Host-guard claim: %v", c.name, err)
		}
	}
}

// TestQooqdRefusesToStartExposedWithoutToken runs the real binary: the check
// only matters if main actually stops on it, before docker or the store are
// touched.
func TestQooqdRefusesToStartExposedWithoutToken(t *testing.T) {
	if testing.Short() {
		t.Skip("builds qooqd")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "qooqd")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-listen", "0.0.0.0:0", "-data", filepath.Join(dir, "qooq.db"), "-instance", "authtest")
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "DOCKER_HOST=unix:///nonexistent.sock"}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("qooqd did not exit:\n%s", out)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("want exit 2, got %v:\n%s", err, out)
	}
	if !strings.Contains(string(out), "refusing to start") || !strings.Contains(string(out), "QOOQ_TOKEN") {
		t.Errorf("refusal does not explain itself:\n%s", out)
	}
}
