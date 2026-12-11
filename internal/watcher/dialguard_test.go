package watcher

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"go.uber.org/zap"

	"github.com/qooqapp/qooq/pkg/client"
)

const tenantNS = "acct--prod"

// gitHTTPServer serves a one-commit repository at /repo over git's smart
// HTTP protocol (git http-backend — the file:// clones elsewhere in these
// tests use the git binary too) on a loopback port, and counts the requests
// it answered.
func gitHTTPServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "repo")
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if _, err := wt.Add("README"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@x", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	var hits atomic.Int32
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(hs.Close)
	return hs, &hits
}

// mapResolver answers names from a table, and fails every other lookup.
type mapResolver map[string][]netip.Addr

func (m mapResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := m[host]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

func withResolver(t *testing.T, r addrResolver) {
	t.Helper()
	old := tenantResolver
	tenantResolver = r
	t.Cleanup(func() { tenantResolver = old })
}

func tenantTarget(repoURL string) *Target {
	return &Target{Name: "web", RepoURL: repoURL, Branch: "master",
		DeploySpec: `{"namespace":"` + tenantNS + `"}`}
}

// The setup the guard exists for: a name the control plane would accept as a
// public host, resolving to the node's own loopback. Refused at dial time, on
// both the ls-remote and the clone, without the server ever being reached
// and without the error saying where the name led.
func TestTenantGitRefusesANameResolvingToLoopback(t *testing.T) {
	hs, hits := gitHTTPServer(t)
	u, _ := url.Parse(hs.URL)
	withResolver(t, mapResolver{"git.example.test": {netip.MustParseAddr("127.0.0.1")}})
	repoURL := "http://git.example.test:" + u.Port() + "/repo"
	tg := tenantTarget(repoURL)

	_, err := ResolveRemoteHead(tg, gitAuth{})
	assertBlocked(t, "remote head", err)
	_, err = cloneBranch(tg, t.TempDir(), gitAuth{})
	assertBlocked(t, "clone", err)
	if n := hits.Load(); n != 0 {
		t.Errorf("the loopback server answered %d requests", n)
	}
}

func assertBlocked(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: a tenant fetched from a name resolving to loopback", what)
	}
	if !strings.Contains(err.Error(), "internal address") {
		t.Fatalf("%s: err = %v, want the internal-address refusal", what, err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("%s: the error names the address the name resolved to: %v", what, err)
	}
}

// A stack's own repository has no deploy spec; its namespace is its name.
func TestTenantStackRepoIsGuarded(t *testing.T) {
	hs, hits := gitHTTPServer(t)
	u, _ := url.Parse(hs.URL)
	withResolver(t, mapResolver{"git.example.test": {netip.MustParseAddr("127.0.0.1")}})
	stack := &Stack{Name: tenantNS, RepoURL: "http://git.example.test:" + u.Port() + "/repo", Branch: "master"}

	_, err := cloneBranch(stack.sourceTarget(), t.TempDir(), gitAuth{})
	assertBlocked(t, "stack clone", err)

	w := &Watcher{log: zap.NewNop()}
	_, err = w.syncStackManifest(stack)
	assertBlocked(t, "stack manifest", err)
	if n := hits.Load(); n != 0 {
		t.Errorf("the loopback server answered %d requests", n)
	}
}

// A public URL answering with a redirect into the network: the redirect is
// not followed. The dial check is opened up here so the redirect is the only
// thing standing between the clone and the second server.
func TestTenantGitDoesNotFollowRedirects(t *testing.T) {
	inner, innerHits := gitHTTPServer(t)
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(outer.Close)
	old := checkDialAddress
	checkDialAddress = func(string, string) error { return nil }
	t.Cleanup(func() { checkDialAddress = old })

	tg := tenantTarget(outer.URL + "/repo")
	if _, err := cloneBranch(tg, t.TempDir(), gitAuth{}); err == nil {
		t.Fatal("a tenant clone followed a redirect")
	}
	if _, err := ResolveRemoteHead(tg, gitAuth{}); err == nil {
		t.Fatal("a tenant ls-remote followed a redirect")
	}
	if n := innerHits.Load(); n != 0 {
		t.Errorf("the redirect target answered %d requests", n)
	}
}

// The offline product is unchanged: its own loopback git server clones fine,
// over the same go-git transport as before.
func TestOfflineTargetStillClonesFromLoopback(t *testing.T) {
	hs, _ := gitHTTPServer(t)
	tg := &Target{Name: "web", RepoURL: hs.URL + "/repo", Branch: "master"}
	head, err := ResolveRemoteHead(tg, gitAuth{})
	if err != nil {
		t.Fatalf("remote head: %v", err)
	}
	got, err := cloneBranch(tg, t.TempDir(), gitAuth{})
	if err != nil {
		t.Fatalf("clone: %v", err)
	}
	if got != head {
		t.Errorf("clone HEAD %s != remote head %s", got, head)
	}
	if u, _ := repoURLFor(tg); u != tg.RepoURL {
		t.Errorf("an offline target's URL was rewritten to %q", u)
	}
}

// The guarded transport itself still works when the address is public — here
// a loopback server let through by the dial check, to prove the scheme
// rewrite produces a working clone and not just a failing one.
func TestTenantCloneWorksWhenTheAddressIsAllowed(t *testing.T) {
	hs, hits := gitHTTPServer(t)
	old := checkDialAddress
	checkDialAddress = func(string, string) error { return nil }
	t.Cleanup(func() { checkDialAddress = old })

	if _, err := cloneBranch(tenantTarget(hs.URL+"/repo"), t.TempDir(), gitAuth{}); err != nil {
		t.Fatalf("clone: %v", err)
	}
	if hits.Load() == 0 {
		t.Error("the server was never asked")
	}
}

func TestTenantRepoRefusesNonHTTPSchemes(t *testing.T) {
	for _, u := range []string{"ssh://git@example.com/a/b.git", "git@example.com:a/b.git",
		"git://example.com/a/b.git"} {
		if _, err := repoURLFor(tenantTarget(u)); err == nil {
			t.Errorf("%s: accepted for a tenant", u)
		}
		if got, err := repoURLFor(&Target{RepoURL: u}); err != nil || got != u {
			t.Errorf("%s: offline target got %q, %v", u, got, err)
		}
	}
}

// file:// dials nothing; whether a tenant may use it is untrusted_repos'
// decision (checkRepoURLAllowed), not this guard's.
func TestTenantFileURLIsLeftToTheTrustSetting(t *testing.T) {
	if got, err := repoURLFor(tenantTarget("file:///srv/repo")); err != nil || got != "file:///srv/repo" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestBlockedIP(t *testing.T) {
	blocked := []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "::1", "::", "fe80::1", "fd00::1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "2002:7f00:1::1", "2002:a9fe:a9fe::1",
		"::7f00:1", "::808:808", "fec0::1", "198.18.0.1", "198.19.255.255", "240.0.0.1",
		"255.255.255.255", "192.0.0.8", "2001:0:4136:e378:8000:63bf:3fff:fdd2"}
	for _, s := range blocked {
		if !blockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s is not blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "140.82.112.3", "2606:4700::1111", "100.128.0.1",
		"64:ff9b::808:808", "2002:808:808::1", "198.20.0.1", "192.0.1.1"} {
		if blockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s is blocked", s)
		}
	}
}

func TestImageRegistryHost(t *testing.T) {
	cases := map[string]string{
		"nginx":                   "",
		"library/nginx:1.27":      "",
		"docker.io/library/nginx": "",
		"ghcr.io/a/b:1":           "ghcr.io",
		"localhost/app":           "localhost",
		"localhost:5000/app":      "localhost",
		"LOCALHOST/x:1":           "LOCALHOST",
		"Internal/app":            "Internal",
		"registry.local:5000/app@sha256:" + strings.Repeat("a", 64): "registry.local",
		"10.0.0.5:5000/app": "10.0.0.5",
		"[::1]:5000/app":    "::1",
		"user/app":          "",
	}
	for ref, want := range cases {
		got, err := imageRegistryHost(ref)
		if err != nil || got != want {
			t.Errorf("%s: host %q, %v; want %q", ref, got, err, want)
		}
	}
}

func TestCheckImageRegistryAllowed(t *testing.T) {
	withResolver(t, mapResolver{
		"reg.example.test":    {netip.MustParseAddr("10.0.0.5")},
		"Internal":            {netip.MustParseAddr("10.0.0.5")},
		"mixed.example.test":  {netip.MustParseAddr("140.82.112.3"), netip.MustParseAddr("192.168.0.9")},
		"public.example.test": {netip.MustParseAddr("140.82.112.3")},
	})
	ctx := context.Background()
	for _, ref := range []string{"reg.example.test/app:1", "mixed.example.test/app", "localhost:5000/app",
		"LOCALHOST/x:1", "Internal/app",
		"169.254.169.254/app", "[::1]:5000/app"} {
		err := checkImageRegistryAllowed(ctx, nil, tenantNS, ref)
		if err == nil || !errors.Is(err, errBlockedAddress) {
			t.Errorf("%s: err = %v, want refused", ref, err)
			continue
		}
		if isNotTheRepository(err) {
			t.Errorf("%s: refusal marked as not the repository's fault", ref)
		}
		for _, ip := range []string{"10.0.0.5", "192.168.0.9"} {
			if strings.Contains(err.Error(), ip) {
				t.Errorf("%s: error names the resolved address: %v", ref, err)
			}
		}
	}
	for _, ref := range []string{"nginx:1.27", "library/redis", "public.example.test/app"} {
		if err := checkImageRegistryAllowed(ctx, nil, tenantNS, ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	// A reference Docker would not parse is refused (qooqd could not pull it).
	if err := checkImageRegistryAllowed(ctx, nil, tenantNS, "[::ffff:127.0.0.1]:5000/app"); err == nil {
		t.Error("an unparseable reference was let through")
	}
	// A failed lookup is refused but not counted against the target.
	if err := checkImageRegistryAllowed(ctx, nil, tenantNS, "unknown.example.test/app"); err == nil || !isNotTheRepository(err) {
		t.Errorf("failed lookup: err = %v, want a not-the-repository refusal", err)
	}
	// Offline: a LAN registry is ordinary.
	if err := checkImageRegistryAllowed(ctx, nil, "default", "reg.example.test/app:1"); err != nil {
		t.Errorf("offline target refused: %v", err)
	}
}

// The poll path: refused before qooqd is asked anything, and recorded as a
// failure of the target.
func TestTenantImagePollRefusesAnInternalRegistry(t *testing.T) {
	withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
	d := &imageDaemon{digests: map[string]string{}}
	w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop()}
	tg := &Target{Name: "img", ComponentName: "img", DeployMode: DeployModeImage,
		ImageRef: "reg.example.test/app:1", DeploySpec: `{"namespace":"` + tenantNS + `"}`}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	w.checkAndMaybeDeployImage(context.Background(), tg)
	row := reload(t, w, tg.ID)
	if row.LastBuildStatus != BuildStatusFailed || !strings.Contains(row.LastBuildError, "internal address") {
		t.Fatalf("status=%q err=%q, want failed with the refusal", row.LastBuildStatus, row.LastBuildError)
	}
	if strings.Contains(row.LastBuildError, "10.0.0.5") {
		t.Errorf("the recorded error names the resolved address: %s", row.LastBuildError)
	}
	if len(d.upserts) != 0 {
		t.Errorf("deployed anyway: %v", d.upserts)
	}
}

// The deploy-by-image API: the same refusal, as a 422, with the row untouched.
func TestTenantImageDeployAPIRefusesAnInternalRegistry(t *testing.T) {
	withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
	d := &imageDaemon{digests: map[string]string{}}
	w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop()}
	tg := &Target{Name: "img", ComponentName: "img", DeployMode: DeployModeImage,
		ImageRef: "ghcr.io/a/app:1", BuildGeneration: 2, LastBuildStatus: BuildStatusSuccess,
		DeploySpec: `{"namespace":"` + tenantNS + `"}`}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	rec := ciDeploy(t, w, "reg.example.test/app:2")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("deploy = %d %s, want 422", rec.Code, rec.Body.String())
	}
	if row := reload(t, w, tg.ID); row.BuildGeneration != 2 || row.ImageRef != "ghcr.io/a/app:1" {
		t.Errorf("the refused request changed the row: gen=%d ref=%q", row.BuildGeneration, row.ImageRef)
	}
	if len(d.upserts) != 0 {
		t.Errorf("deployed anyway: %v", d.upserts)
	}
}

// A name answering with both a public and an internal address is refused
// before anything is dialled. The loopback test server stands in for the
// "public" answer (let through by the dial check), so dialling in order would
// have reached it and cloned.
func TestTenantGitRefusesANameWithAnyInternalAnswer(t *testing.T) {
	hs, hits := gitHTTPServer(t)
	u, _ := url.Parse(hs.URL)
	public := "127.0.0.1:" + u.Port()
	old := checkDialAddress
	checkDialAddress = func(network, address string) error {
		if address == public {
			return nil
		}
		return old(network, address)
	}
	t.Cleanup(func() { checkDialAddress = old })
	withResolver(t, mapResolver{"git.example.test": {
		netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.0.0.9")}})

	tg := tenantTarget("http://git.example.test:" + u.Port() + "/repo")
	_, err := cloneBranch(tg, t.TempDir(), gitAuth{})
	if err == nil || !errors.Is(err, errBlockedAddress) && !strings.Contains(err.Error(), "internal address") {
		t.Fatalf("clone err = %v, want refused", err)
	}
	if strings.Contains(err.Error(), "10.0.0.9") {
		t.Errorf("the error names the internal answer: %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the server answered %d requests", n)
	}
}

// Even if redirects were followed, each hop is dialled through the guard:
// the redirect into loopback is refused at the dial.
func TestARedirectHopIsStillDialChecked(t *testing.T) {
	inner, innerHits := gitHTTPServer(t)
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(outer.Close)
	ou, _ := url.Parse(outer.URL)
	old := checkDialAddress
	checkDialAddress = func(network, address string) error {
		if address == "127.0.0.1:"+ou.Port() {
			return nil
		}
		return old(network, address)
	}
	t.Cleanup(func() { checkDialAddress = old })

	c := newGuardedHTTPClient()
	c.CheckRedirect = nil // follow, as net/http does by default
	resp, err := c.Get(outer.URL + "/repo/info/refs?service=git-upload-pack")
	if err == nil {
		resp.Body.Close()
		t.Fatalf("the redirect into loopback was followed: %s", resp.Status)
	}
	if !errors.Is(err, errBlockedAddress) {
		t.Errorf("err = %v, want the dial refusal", err)
	}
	if n := innerHits.Load(); n != 0 {
		t.Errorf("the redirect target answered %d requests", n)
	}
}

// A lookup failure tells the tenant the name, not the resolver's error (which
// names the DNS server).
func TestALookupFailureDoesNotEchoTheResolver(t *testing.T) {
	withResolver(t, failingResolver{})
	err := checkImageRegistryAllowed(context.Background(), nil, tenantNS, "reg.example.test/app")
	if err == nil || !strings.Contains(err.Error(), "cannot resolve reg.example.test") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "10.9.9.9") {
		t.Errorf("the error echoes the resolver: %v", err)
	}
	_, err = guardedDialContext(context.Background(), "tcp", "git.example.test:443")
	if err == nil || strings.Contains(err.Error(), "10.9.9.9") {
		t.Errorf("dial err = %v", err)
	}
}

type failingResolver struct{}

func (failingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, &net.DNSError{Err: "no such host", Name: "x", Server: "10.9.9.9:53", IsNotFound: true}
}

// The services path: a service image is pulled by qooqd for the tenant.
func TestTenantServiceImageOnAnInternalRegistryIsRefused(t *testing.T) {
	withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
	d := &daemonStub{}
	w := testWatcherWithDB(t)
	w.client = d.start(t)
	tg := lifecycleTarget()
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	mf := &manifest{Services: map[string]manifestService{
		"db": {Type: "postgres", Image: "reg.example.test/postgres:16"}}}
	_, _, err := w.applyServicesTopology(context.Background(), tg, mf, "acme--prod", "",
		newInterpolationScope(w.newSecretResolver("acme--prod")))
	if err == nil || !errors.Is(err, errBlockedAddress) {
		t.Fatalf("err = %v, want the registry refusal", err)
	}
	for _, r := range d.requests {
		if strings.HasPrefix(r, "PUT ") || strings.HasPrefix(r, "POST ") {
			t.Errorf("qooqd was asked to act: %v", d.requests)
			break
		}
	}
}

// The build path: a tenant Dockerfile FROM an internal registry fails the
// build before the build node is asked to pull or build anything.
func TestTenantBaseImageOnAnInternalRegistryFailsTheBuild(t *testing.T) {
	withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM reg.example.test/base:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if _, err := wt.Add("Dockerfile"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@x", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: client.New(srv.URL)}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file://" + dir,
		Branch: head.Name().Short(), Dockerfile: "Dockerfile", ManifestPath: "-",
		DeploySpec: `{"namespace":"` + tenantNS + `"}`}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	err = w.runPipeline(t.Context(), tg)
	if err == nil || !errors.Is(err, errBlockedAddress) {
		t.Fatalf("pipeline err = %v, want the registry refusal", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, h := range hits {
		if h == "POST /v1/images/pull" || h == "POST /v1/images/build" {
			t.Errorf("the build node was asked to %s", h)
		}
	}
}

// tenantBuild runs the pipeline for a tenant target whose Dockerfile is
// dockerfile, against a build node that answers everything, and returns the
// pipeline's error and what the build node was asked.
func tenantBuild(t *testing.T, dockerfile string, setup ...func(*Watcher)) (error, []string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if _, err := wt.Add("Dockerfile"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@x", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/images/build" {
			// Stop here: reaching the build is the point.
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"stop"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: client.New(srv.URL)}
	for _, f := range setup {
		f(w)
	}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file://" + dir,
		Branch: head.Name().Short(), Dockerfile: "Dockerfile", ManifestPath: "-",
		DeploySpec: `{"namespace":"` + tenantNS + `"}`}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	err = w.runPipeline(t.Context(), tg)
	mu.Lock()
	defer mu.Unlock()
	return err, append([]string(nil), hits...)
}

// The classic builder pulls the image a COPY --from names when it is not a
// stage: checked like a FROM.
func TestTenantCopyFromAnInternalRegistryFailsTheBuild(t *testing.T) {
	withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
	err, hits := tenantBuild(t, "FROM alpine:3.20\nCOPY --from=reg.example.test:5000/x /a /b\n")
	if err == nil || !errors.Is(err, errBlockedAddress) {
		t.Fatalf("pipeline err = %v, want the registry refusal", err)
	}
	for _, h := range hits {
		if h == "POST /v1/images/build" {
			t.Errorf("the build node was asked to build")
		}
	}
}

// A stage name (any case) or a stage index is not an image: not refused, not
// even looked up, and the build goes ahead.
func TestTenantCopyFromAStageIsNotChecked(t *testing.T) {
	withResolver(t, lookupForbidden{t})
	// lookupForbidden fails the test on any DNS lookup. (A stage name has no
	// "/", so even mistaken for an image it would parse as Docker Hub; the
	// exclusion itself is pinned by TestCopyFromIsNotAddedToTheRefreshList.)
	err, hits := tenantBuild(t, "FROM alpine:3.20 AS Build.Stage\nRUN true\n"+
		"FROM alpine:3.20\nCOPY --from=build.stage /a /b\nCOPY --from=0 /c /d\n")
	if errors.Is(err, errBlockedAddress) {
		t.Fatalf("a stage reference was refused: %v", err)
	}
	built := false
	for _, h := range hits {
		built = built || h == "POST /v1/images/build"
	}
	if !built {
		t.Errorf("the build never started (err %v, hits %v)", err, hits)
	}
}

type lookupForbidden struct{ t *testing.T }

func (l lookupForbidden) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	l.t.Errorf("looked up %q", host)
	return nil, errors.New("forbidden")
}

// The refresh list is FROM-only, as before: COPY --from images are checked
// for tenants but never pulled by the refresher.
func TestCopyFromIsNotAddedToTheRefreshList(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(p, []byte("FROM alpine AS b\nFROM nginx\nCOPY --from=reg.example.test/x /a /b\nCOPY --from=B /c /d\nCOPY --from=1 /e /f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bases, err := dockerfileBases(p)
	if err != nil || strings.Join(bases, ",") != "alpine,nginx" {
		t.Errorf("bases = %v, %v", bases, err)
	}
	_, copyFrom, _ := dockerfileRefs(p)
	if strings.Join(copyFrom, ",") != "reg.example.test/x" {
		t.Errorf("copy --from refs = %v", copyFrom)
	}
}

// The builder joins continuation lines before it parses; so must the check.
func TestTenantContinuedLinesAreChecked(t *testing.T) {
	cases := map[string]string{
		"FROM": "FROM \\\nreg.example.test:5000/x\n",
		"COPY --from": "FROM alpine:3.20\nCOPY \\\n  # a comment inside the continuation\n\n" +
			"  --from=reg.example.test:5000/x /a /b\n",
		"backtick escape": "# escape=`\nFROM alpine:3.20\nCOPY `\n--from=reg.example.test:5000/x C:\\a C:\\b\n",
		"split host":      "FROM reg.exa\\\nmple.test:5000/x\n",
	}
	for name, dockerfile := range cases {
		t.Run(name, func(t *testing.T) {
			withResolver(t, mapResolver{"reg.example.test": {netip.MustParseAddr("10.0.0.5")}})
			err, hits := tenantBuild(t, dockerfile)
			if err == nil || !errors.Is(err, errBlockedAddress) {
				t.Fatalf("pipeline err = %v, want the registry refusal", err)
			}
			for _, h := range hits {
				if h == "POST /v1/images/build" {
					t.Errorf("the build node was asked to build")
				}
			}
		})
	}
}

func TestDockerfileLogicalLines(t *testing.T) {
	src := "# syntax=docker/dockerfile:1\n# escape=`\n\nFROM alpine `\n  AS base\nRUN echo \\\nCOPY --from=base /a /b\n"
	got, err := dockerfileLogicalLines(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"FROM alpine   AS base", "RUN echo \\", "COPY --from=base /a /b"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("lines = %q, want %q", got, want)
	}
	// A plain Dockerfile still lists the same bases, in order.
	p := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(p, []byte("FROM golang:1.25 AS build\nRUN go build\nFROM build AS test\nFROM scratch\nFROM alpine:3.20\nCOPY --from=build /x /x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if bases, err := dockerfileBases(p); err != nil || strings.Join(bases, ",") != "golang:1.25,alpine:3.20" {
		t.Errorf("bases = %v, %v", bases, err)
	}
}
