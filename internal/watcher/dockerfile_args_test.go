package watcher

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func builtImage(hits []string) bool {
	for _, h := range hits {
		if h == "POST /v1/images/build" {
			return true
		}
	}
	return false
}

// An image named through a global ARG is checked against its default, the
// way the builder resolves it: `ARG BASE=<internal registry>` plus `FROM
// $BASE` is refused like the literal would be.
func TestTenantARGImageIsExpandedAndChecked(t *testing.T) {
	cases := map[string]string{
		"$X":      "ARG BASE=reg.example.test:5000/x\nFROM $BASE\n",
		"${X}":    "ARG BASE=reg.example.test:5000/x\nFROM ${BASE} AS app\n",
		"quoted":  "ARG BASE=\"reg.example.test:5000/x\"\nFROM $BASE\n",
		"chained": "ARG REG=reg.example.test:5000\nARG BASE=${REG}/x\nFROM $BASE:1\n",
		"partial": "ARG HOST=reg.example.test\nFROM $HOST:5000/x\n",
		"multi":   "ARG A=1 REG=reg.example.test:5000\nFROM alpine:3.20 AS s\nFROM ${REG}/x\n",
	}
	for name, dockerfile := range cases {
		t.Run(name, func(t *testing.T) {
			withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
			hits, err := tenantBuild(t, dockerfile)
			if err == nil || !errors.Is(err, errBlockedAddress) {
				t.Fatalf("pipeline err = %v, want the registry refusal", err)
			}
			if builtImage(hits) {
				t.Errorf("the build node was asked to build")
			}
		})
	}
}

// What cannot be resolved for certain before the build fails a tenant's
// build, naming the instruction.
func TestTenantUnresolvableARGImageIsRefused(t *testing.T) {
	cases := map[string]struct{ dockerfile, line string }{
		"no default":        {"ARG BASE\nFROM $BASE\n", "FROM $BASE"},
		"undeclared":        {"FROM ${NOPE}/x\n", "FROM ${NOPE}/x"},
		"stage-scoped ARG":  {"FROM alpine:3.20\nARG B=reg.example.test:5000/x\nFROM $B\n", "FROM $B"},
		"default form":      {"ARG B\nFROM ${B:-reg.example.test:5000/x}\n", "FROM ${B:-reg.example.test:5000/x}"},
		"copy --from ARG":   {"ARG B=alpine:3.20\nFROM alpine:3.20\nCOPY --from=$B /a /b\n", "COPY --from=$B /a /b"},
		"default from none": {"ARG A\nARG B=$A/x\nFROM $B\n", "FROM $B"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			withResolver(t, lookupForbidden{t})
			hits, err := tenantBuild(t, c.dockerfile)
			if err == nil || !strings.Contains(err.Error(), c.line) {
				t.Fatalf("pipeline err = %v, want a refusal naming %q", err, c.line)
			}
			if builtImage(hits) {
				t.Errorf("the build node was asked to build")
			}
		})
	}
}

// A resolvable ARG naming a public image still builds.
func TestTenantARGImageOnDockerHubBuilds(t *testing.T) {
	withResolver(t, lookupForbidden{t})
	hits, err := tenantBuild(t, "ARG V=3.20\nARG STAGE=build\nFROM alpine:$V AS build\nFROM ${STAGE}\n")
	if !builtImage(hits) {
		t.Fatalf("the build never started (err %v, hits %v)", err, hits)
	}
}

// Outside a tenant namespace nothing changes: the refresh list skips ARG
// references and an unresolvable one is the build's business.
func TestNonTenantARGImageIsUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(p, []byte("ARG BASE\nFROM $BASE\nFROM nginx\nCOPY --from=$BASE /a /b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if bases, err := dockerfileBases(p); err != nil || strings.Join(bases, ",") != "nginx" {
		t.Errorf("bases = %v, %v", bases, err)
	}
	w := &Watcher{log: zap.NewNop()}
	if err := w.refreshBaseImages(t.Context(), "default", p); err != nil {
		t.Errorf("non-tenant refresh = %v, want nil", err)
	}
}

// A Dockerfile the checker cannot read (here a line past the scanner's 1 MiB)
// used to skip the image check and build anyway, so the FROM after it was
// never looked at. A tenant's build now fails, saying why; outside a tenant
// namespace it is still left to the build to report.
func TestTenantUnreadableDockerfileFailsClosed(t *testing.T) {
	withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
	dockerfile := "# " + strings.Repeat("x", 2<<20) + "\nFROM reg.example.test:5000/x\n"
	hits, err := tenantBuild(t, dockerfile)
	if err == nil || !strings.Contains(err.Error(), "could not read it to check the images") {
		t.Fatalf("pipeline err = %v, want the unreadable-Dockerfile refusal", err)
	}
	if strings.Contains(err.Error(), os.TempDir()) || strings.Contains(err.Error(), "/") {
		t.Errorf("refusal names a local path: %v", err)
	}
	if builtImage(hits) {
		t.Errorf("the build node was asked to build")
	}

	p := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(p, []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &Watcher{log: zap.NewNop()}
	if err := w.refreshBaseImages(t.Context(), "default", p); err != nil {
		t.Errorf("non-tenant refresh = %v, want nil (left to the build)", err)
	}
}
