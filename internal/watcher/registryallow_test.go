package watcher

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"go.uber.org/zap"
)

const notAllowed = "is not in " + configTenantAllowedRegistries

func mustAllowlist(t *testing.T, entries ...string) registryAllowlist {
	t.Helper()
	a, err := parseAllowedRegistries(entries)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAllowedRegistriesParse(t *testing.T) {
	a := mustAllowlist(t, " GHCR.io ", "index.docker.io", "registry.example.test:5000", "localhost:5000")
	if got := strings.Join(a, ","); got != "ghcr.io,docker.io,registry.example.test:5000,localhost:5000" {
		t.Errorf("normalized = %s", got)
	}
	for _, bad := range [][]string{
		{"https://ghcr.io"}, {"ghcr.io/org"}, {""}, {"ghcr.io", " "}, {"docker.io@sha256"},
		{"not a host"}, {"bare"},
	} {
		if _, err := parseAllowedRegistries(bad); err == nil || !strings.Contains(err.Error(), configTenantAllowedRegistries) {
			t.Errorf("%q: err = %v, want a refusal naming the setting", bad, err)
		}
	}
	if a, err := parseAllowedRegistries(nil); err != nil || a != nil {
		t.Errorf("empty = %v, %v; want off", a, err)
	}
}

// The env form is one comma-separated string; the YAML form a list. Both are
// read, an empty value is off, and a malformed one is an error (which OnStart
// returns, stopping the watcher).
func TestReadAllowedRegistries(t *testing.T) {
	t.Cleanup(func() { viper.Set(configTenantAllowedRegistries, nil) })
	cases := []struct {
		val     any
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"docker.io, ghcr.io,quay.io", "docker.io,ghcr.io,quay.io", false},
		{[]any{"ghcr.io", "registry-1.docker.io"}, "ghcr.io,docker.io", false},
		{"docker.io,,ghcr.io", "", true},
		{"docker.io,", "", true},
		{"https://ghcr.io", "", true},
		{"ghcr.io/org", "", true},
	}
	for _, c := range cases {
		viper.Set(configTenantAllowedRegistries, c.val)
		a, err := readAllowedRegistries()
		if (err != nil) != c.wantErr || strings.Join(a, ",") != c.want {
			t.Errorf("%v: %v, %v; want %q (err %v)", c.val, a, err, c.want, c.wantErr)
		}
	}
}

// nginx is Docker Hub, which the list calls docker.io under any of its names.
func TestAllowlistDockerHubNames(t *testing.T) {
	if d, err := imageRegistryDomain("nginx"); err != nil || d != "docker.io" {
		t.Fatalf("nginx domain = %q, %v", d, err)
	}
	// registry-1.docker.io is not Docker Hub's short form to Docker, so it is
	// still address-checked once the list admits it.
	withResolver(t, mapResolver{"registry-1.docker.io": {netip.MustParseAddr("203.0.113.10")}})
	ctx := context.Background()
	for _, entry := range []string{"docker.io", "index.docker.io", "registry-1.docker.io", "DOCKER.IO"} {
		a := mustAllowlist(t, entry)
		for _, ref := range []string{"nginx", "library/redis:7", "docker.io/library/nginx",
			"index.docker.io/library/nginx", "registry-1.docker.io/library/nginx"} {
			if err := checkImageRegistryAllowed(ctx, a, tenantNS, ref); err != nil {
				t.Errorf("list %s, %s: %v", entry, ref, err)
			}
		}
	}
	err := checkImageRegistryAllowed(ctx, mustAllowlist(t, "ghcr.io"), tenantNS, "nginx")
	if err == nil || err.Error() != `registry "docker.io" `+notAllowed {
		t.Errorf("nginx off the list: %v", err)
	}
}

// host:port must match exactly; case does not matter.
func TestAllowlistMatchesHostPortExactly(t *testing.T) {
	withResolver(t, mapResolver{"REG.example.test": {netip.MustParseAddr("203.0.113.10")}})
	ctx := context.Background()
	a := mustAllowlist(t, "reg.example.test:5000")
	if err := checkImageRegistryAllowed(ctx, a, tenantNS, "REG.example.test:5000/app"); err != nil {
		t.Errorf("same host:port, other case: %v", err)
	}
	for _, ref := range []string{"reg.example.test/app", "reg.example.test:5001/app"} {
		if err := checkImageRegistryAllowed(ctx, a, tenantNS, ref); err == nil || !strings.Contains(err.Error(), notAllowed) {
			t.Errorf("%s: %v, want refused", ref, err)
		}
	}
}

// The list does not reach non-tenant namespaces, and when it is off tenant
// images are handled exactly as before (the address check alone).
func TestAllowlistScope(t *testing.T) {
	withResolver(t, mapResolver{
		"reg.example.test":    {netip.MustParseAddr("10.0.0.5")},
		"public.example.test": {netip.MustParseAddr("203.0.113.10")},
	})
	ctx := context.Background()
	a := mustAllowlist(t, "ghcr.io")
	for _, ref := range []string{"reg.example.test/app", "public.example.test/app", "nginx"} {
		if err := checkImageRegistryAllowed(ctx, a, "default", ref); err != nil {
			t.Errorf("non-tenant %s: %v", ref, err)
		}
	}
	if err := checkImageRegistryAllowed(ctx, nil, tenantNS, "public.example.test/app"); err != nil {
		t.Errorf("off, public registry: %v", err)
	}
	if err := checkImageRegistryAllowed(ctx, nil, tenantNS, "reg.example.test/app"); !errors.Is(err, errBlockedAddress) {
		t.Errorf("off, internal registry: %v, want the address refusal as before", err)
	}
}

// The image poll: off the list is refused before any lookup or request to
// qooqd; on it (and public) the image deploys.
func TestTenantImagePollHonoursTheAllowlist(t *testing.T) {
	run := func(t *testing.T, ns, ref string) (Target, *imageDaemon) {
		d := &imageDaemon{digests: map[string]string{ref: "sha256:" + strings.Repeat("a", 64)}}
		w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop(),
			allowedRegistries: mustAllowlist(t, "ghcr.io")}
		tg := &Target{Name: "img", ComponentName: "img", DeployMode: DeployModeImage,
			ImageRef: ref, DeploySpec: `{"namespace":"` + ns + `"}`}
		if err := w.db.Create(tg).Error; err != nil {
			t.Fatal(err)
		}
		w.checkAndMaybeDeployImage(context.Background(), tg)
		return reload(t, w, tg.ID), d
	}
	t.Run("refused", func(t *testing.T) {
		withResolver(t, lookupForbidden{t})
		row, d := run(t, tenantNS, "reg.example.test/app:1")
		if row.LastBuildStatus != BuildStatusFailed || !strings.Contains(row.LastBuildError, `registry "reg.example.test" `+notAllowed) {
			t.Fatalf("status=%q err=%q", row.LastBuildStatus, row.LastBuildError)
		}
		if len(d.upserts) != 0 {
			t.Errorf("deployed anyway: %v", d.upserts)
		}
	})
	t.Run("allowed", func(t *testing.T) {
		withResolver(t, mapResolver{"ghcr.io": {netip.MustParseAddr("203.0.113.10")}})
		if row, d := run(t, tenantNS, "ghcr.io/a/app:1"); len(d.upserts) != 1 {
			t.Errorf("not deployed: status=%q err=%q", row.LastBuildStatus, row.LastBuildError)
		}
	})
	t.Run("non-tenant", func(t *testing.T) {
		withResolver(t, lookupForbidden{t})
		if row, d := run(t, "default", "reg.example.test/app:1"); len(d.upserts) != 1 {
			t.Errorf("not deployed: status=%q err=%q", row.LastBuildStatus, row.LastBuildError)
		}
	})
}

// The deploy-by-image API refuses an image off the list with a 422.
func TestTenantImageDeployAPIHonoursTheAllowlist(t *testing.T) {
	withResolver(t, lookupForbidden{t})
	d := &imageDaemon{digests: map[string]string{}}
	w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop(),
		allowedRegistries: mustAllowlist(t, "ghcr.io")}
	tg := &Target{Name: "img", ComponentName: "img", DeployMode: DeployModeImage,
		ImageRef: "ghcr.io/a/app:1", DeploySpec: `{"namespace":"` + tenantNS + `"}`}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	rec := ciDeploy(t, w, "reg.example.test/app:2")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), notAllowed) {
		t.Fatalf("deploy = %d %s, want 422 naming the setting", rec.Code, rec.Body.String())
	}
	if len(d.upserts) != 0 {
		t.Errorf("deployed anyway: %v", d.upserts)
	}
}

// services: a service image off the list is refused without a lookup; one on
// the list still goes through the address check.
func TestTenantServiceImageHonoursTheAllowlist(t *testing.T) {
	run := func(t *testing.T, image string) (*daemonStub, error) {
		d := &daemonStub{}
		w := testWatcherWithDB(t)
		w.client = d.start(t)
		w.allowedRegistries = mustAllowlist(t, "reg.example.test")
		tg := lifecycleTarget()
		if err := w.db.Create(tg).Error; err != nil {
			t.Fatal(err)
		}
		mf := &manifest{Services: map[string]manifestService{"db": {Type: "postgres", Image: image}}}
		_, _, err := w.applyServicesTopology(context.Background(), tg, mf, "acme--prod", "",
			newInterpolationScope(w.newSecretResolver("acme--prod")))
		return d, err
	}
	noActions := func(t *testing.T, d *daemonStub) {
		for _, r := range d.requests {
			if strings.HasPrefix(r, "PUT ") || strings.HasPrefix(r, "POST ") {
				t.Errorf("qooqd was asked to act: %v", d.requests)
				return
			}
		}
	}
	t.Run("off the list", func(t *testing.T) {
		withResolver(t, lookupForbidden{t})
		d, err := run(t, "other.example.test/postgres:16")
		if err == nil || !strings.Contains(err.Error(), `registry "other.example.test" `+notAllowed) {
			t.Fatalf("err = %v, want the allowlist refusal", err)
		}
		noActions(t, d)
	})
	t.Run("on the list, internal address", func(t *testing.T) {
		withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
		d, err := run(t, "reg.example.test/postgres:16")
		if err == nil || !errors.Is(err, errBlockedAddress) {
			t.Fatalf("err = %v, want the address refusal", err)
		}
		noActions(t, d)
	})
}

// Dockerfile: FROM, COPY --from and an ARG-built FROM off the list fail the
// build before the build node is asked anything; on the list the build runs.
func TestTenantDockerfileImagesHonourTheAllowlist(t *testing.T) {
	allow := func(entries ...string) func(*Watcher) {
		return func(w *Watcher) { w.allowedRegistries = mustAllowlist(t, entries...) }
	}
	refused := map[string]struct{ dockerfile, registry string }{
		"FROM":        {"FROM reg.example.test/base:1\n", "reg.example.test"},
		"FROM hub":    {"FROM nginx\n", "docker.io"},
		"COPY --from": {"FROM ghcr.io/a/base:1\nCOPY --from=quay.io/x/y:1 /a /b\n", "quay.io"},
		"ARG":         {"ARG REG=reg.example.test\nFROM ${REG}/base:1\n", "reg.example.test"},
	}
	for name, c := range refused {
		t.Run(name, func(t *testing.T) {
			// Only the listed registry may be looked up.
			withResolver(t, mapResolver{"ghcr.io": {netip.MustParseAddr("203.0.113.10")}})
			hits, err := tenantBuild(t, c.dockerfile, allow("ghcr.io"))
			if err == nil || !strings.Contains(err.Error(), `registry "`+c.registry+`" `+notAllowed) {
				t.Fatalf("pipeline err = %v, want the allowlist refusal", err)
			}
			if builtImage(hits) {
				t.Errorf("the build node was asked to build")
			}
		})
	}
	t.Run("allowed", func(t *testing.T) {
		withResolver(t, mapResolver{"ghcr.io": {netip.MustParseAddr("203.0.113.10")}})
		hits, err := tenantBuild(t, "FROM ghcr.io/a/base:1\nFROM nginx\nCOPY --from=ghcr.io/a/x /a /b\n",
			allow("ghcr.io", "docker.io"))
		if !builtImage(hits) {
			t.Fatalf("the build never started (err %v, hits %v)", err, hits)
		}
	})
}
