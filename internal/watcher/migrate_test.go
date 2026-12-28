package watcher

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/qooqapp/qooq/pkg/client"
	"github.com/qooqapp/qooq/pkg/watcherclient"
)

const (
	keyA       = "source-node-secret-key"
	keyB       = "destination-node-secret-key"
	passphrase = "correct horse battery staple"
	acmeNS     = "acme--prod"
)

// restoreDaemon is a stateful stand-in for qooqd: enough of list/get/deploy and
// groups for export and restore, recording every create in order.
type restoreDaemon struct {
	mu      sync.Mutex
	comps   []client.ComponentResponse
	groups  []client.GroupResponse
	deploys []client.DeployRequest
	// failOnce makes the next deploy of this name answer 500, once.
	failOnce string
	// neverReady makes this component come up Exited and given up on.
	neverReady string
	// loseOnce creates this component and then answers 500, once: the
	// answer to a create that worked got lost.
	loseOnce string
	// noContainer makes the next create of this name record a Failed
	// component with no container: a create cut off mid-way.
	noContainer string
	// failRemove makes removing this component id answer 500.
	failRemove string
	starts     []string
	removes    []string
	nextID     int
}

func (d *restoreDaemon) start(t *testing.T) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

func (d *restoreDaemon) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.URL.Path == "/v1/groups" && r.Method == http.MethodGet:
		reply(200, d.groups)
	case r.URL.Path == "/v1/groups" && r.Method == http.MethodPost:
		var req client.CreateGroupRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		d.nextID++
		g := client.GroupResponse{ID: fmt.Sprintf("g%d", d.nextID), Name: req.Name}
		d.groups = append(d.groups, g)
		reply(201, g)
	case (r.URL.Path == "/v1/components" || r.URL.Path == "/v1/components/") && r.Method == http.MethodGet:
		reply(200, d.comps)
	case (r.URL.Path == "/v1/components" || r.URL.Path == "/v1/components/") && r.Method == http.MethodPost:
		var req client.DeployRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if d.failOnce != "" && d.failOnce == req.Name {
			d.failOnce = ""
			reply(500, client.ErrorResponse{Error: "internal error"})
			return
		}
		for _, c := range d.comps {
			if c.Namespace == req.Namespace && c.Name == req.Name {
				reply(409, client.ErrorResponse{Error: "component name already in use"})
				return
			}
		}
		d.deploys = append(d.deploys, req)
		d.nextID++
		c := client.ComponentResponse{
			ID: fmt.Sprintf("c%d", d.nextID), Namespace: req.Namespace, Name: req.Name, Image: req.Image,
			Command: req.Command, Env: req.Env, Network: req.Network, GroupID: req.GroupID,
			PreviousImage: req.PreviousImage, Phase: "Running", DesiredState: "Running",
			ContainerID: fmt.Sprintf("ctr-c%d", d.nextID), Ports: req.Ports,
		}
		if strings.EqualFold(req.DesiredState, "stopped") {
			c.Phase, c.DesiredState = "Exited", "Stopped"
		}
		if req.Name == d.neverReady {
			c.Phase, c.RestartExhausted = "Exited", true
		}
		c.AdvertiseHost = req.AdvertiseHost
		if d.noContainer == req.Name {
			d.noContainer = ""
			c.Phase, c.ContainerID = "Failed", ""
			d.comps = append(d.comps, c)
			reply(500, client.ErrorResponse{Error: "internal error"})
			return
		}
		d.comps = append(d.comps, c)
		if d.loseOnce == req.Name {
			d.loseOnce = ""
			reply(500, client.ErrorResponse{Error: "internal error"})
			return
		}
		reply(201, c)
	case strings.HasPrefix(r.URL.Path, "/v1/components/") && strings.HasSuffix(r.URL.Path, "/start") && r.Method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/components/"), "/start")
		for i := range d.comps {
			if d.comps[i].ID == id {
				d.comps[i].Phase, d.comps[i].DesiredState = "Running", "Running"
				d.starts = append(d.starts, d.comps[i].Name)
				reply(200, d.comps[i])
				return
			}
		}
		reply(404, client.ErrorResponse{Error: "not found"})
	case strings.HasPrefix(r.URL.Path, "/v1/components/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/v1/components/")
		if id == d.failRemove {
			reply(500, client.ErrorResponse{Error: "internal error"})
			return
		}
		for i := range d.comps {
			if d.comps[i].ID == id {
				d.removes = append(d.removes, id)
				d.comps = append(d.comps[:i], d.comps[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		reply(404, client.ErrorResponse{Error: "not found"})
	case strings.HasPrefix(r.URL.Path, "/v1/components/") && r.Method == http.MethodGet:
		id := strings.TrimPrefix(r.URL.Path, "/v1/components/")
		for _, c := range d.comps {
			if c.ID == id {
				reply(200, c)
				return
			}
		}
		reply(404, client.ErrorResponse{Error: "not found"})
	default:
		reply(404, client.ErrorResponse{Error: "no route " + r.Method + " " + r.URL.Path})
	}
}

func mustEnc(t *testing.T, plain, key string) string {
	t.Helper()
	v, err := encryptCredential(plain, key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func topologyJSON(t *testing.T, services ...watcherclient.TopologyService) string {
	t.Helper()
	b, err := json.Marshal(watcherclient.Topology{Services: services})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sourceNode builds node A: one account target with every secret column
// filled, a namespace secret, history, its components on a fake daemon, plus
// a target of an account whose slug merely starts with "acme".
func sourceNode(t *testing.T) (*Migrator, *restoreDaemon) {
	t.Helper()
	db := newTestDB(t)
	d := &restoreDaemon{
		groups: []client.GroupResponse{{ID: "gA", Name: "acme--prod-web"}},
		comps: []client.ComponentResponse{
			{ID: "a1", Namespace: acmeNS, Name: "web-db", Image: "postgres:16", Phase: "Running", DesiredState: "Running",
				GroupID: "gA", Env: map[string]string{"POSTGRES_PASSWORD": "pw-original"}},
			{ID: "a2", Namespace: acmeNS, Name: "web", Image: "web:v2", PreviousImage: "web:v1", Phase: "Exited",
				DesiredState: "Stopped", GroupID: "gA", Command: []string{"serve"}, AdvertiseHost: "10.0.0.1",
				Ports: []client.PortSpec{{ContainerPort: 8080, HostPort: 19001, AutoAssigned: true}, {ContainerPort: 9090, HostPort: 19500}}},
			{ID: "a3", Namespace: acmeNS, Name: "stray", Image: "stray:1", Phase: "Running"},
			{ID: "a4", Namespace: "acme-corp--prod", Name: "web", Image: "other:1", Phase: "Running"},
		},
	}
	m, err := NewMigrator(MigrateConfig{DB: db, SecretKey: keyA, QooqdAddr: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	m.w.client = d.start(t)

	inputs, _ := json.Marshal(map[string]string{"API_KEY": mustEnc(t, "k-secret", keyA), "MODE": "prod"})
	rows := []Target{
		{
			Name: "acme-web", RepoURL: "https://example.com/acme/web.git", ComponentName: "web",
			DeploySpec:      `{"namespace":"` + acmeNS + `"}`,
			AuthType:        AuthTypeToken,
			AuthCredential:  mustEnc(t, "git-token", keyA),
			WebhookSecret:   mustEnc(t, "hook-secret", keyA),
			ServiceState:    mustEnc(t, `{"db":{"password":"pw-original"}}`, keyA),
			InputValues:     string(inputs),
			Topology:        topologyJSON(t, watcherclient.TopologyService{Name: "db", Component: "web-db", Type: "postgres"}),
			LastCommit:      "abc1234",
			LastBuildStatus: BuildStatusSuccess,
			LastBuildLog:    "step 1/3\nok\n",
			QuotaHold:       "frozen",
			ClaimedBy:       "node-a/watcher",
		},
		{Name: "other-web", RepoURL: "https://example.com/o/web.git", ComponentName: "web",
			DeploySpec: `{"namespace":"acme-corp--prod"}`},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []Secret{
		{Namespace: acmeNS, Name: "STRIPE", Value: mustEnc(t, "sk-live", keyA)},
		{Namespace: "acme-corp--prod", Name: "STRIPE", Value: mustEnc(t, "not-ours", keyA)},
	} {
		if err := db.Create(&s).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range []DeployHistory{
		{TargetName: "acme-web", Generation: 1, Revision: "aaa", Status: BuildStatusSuccess, FinishedAt: time.Now()},
		{TargetName: "acme-web", Generation: 2, Revision: "abc1234", Status: BuildStatusSuccess, FinishedAt: time.Now()},
		{TargetName: "other-web", Generation: 1, Status: BuildStatusSuccess, FinishedAt: time.Now()},
	} {
		if err := db.Create(&h).Error; err != nil {
			t.Fatal(err)
		}
	}
	return m, d
}

func destNode(t *testing.T, key string) *Migrator {
	t.Helper()
	m, err := NewMigrator(MigrateConfig{DB: newTestDB(t), SecretKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func exportTo(t *testing.T, m *Migrator) (string, *ExportSummary) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "acme.bundle")
	sum, err := m.Export(context.Background(), "acme", passphrase, out)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	return out, sum
}

func countRows(t *testing.T, db *gorm.DB, model any) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMigrateRoundTripDifferentKeys(t *testing.T) {
	src, _ := sourceNode(t)
	path, sum := exportTo(t, src)

	if sum.Targets != 1 || sum.Secrets != 1 || sum.History != 2 || sum.Components != 2 {
		t.Fatalf("summary = %+v, want 1 target, 1 secret, 2 history, 2 components", sum)
	}
	if strings.Join(sum.Skipped, ",") != acmeNS+"/stray" {
		t.Fatalf("skipped = %v, want only the unowned acme component", sum.Skipped)
	}
	if strings.Join(sum.Images, ",") != "postgres:16,web:v1,web:v2" {
		t.Fatalf("images = %v", sum.Images)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("bundle mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	raw, _ := os.ReadFile(path)
	for _, s := range []string{"pw-original", "git-token", "sk-live", "k-secret", "acme-web"} {
		if strings.Contains(string(raw), s) {
			t.Fatalf("bundle file holds %q in the clear", s)
		}
	}

	dst := destNode(t, keyB)
	isum, err := dst.Import(path, passphrase, ImportOptions{})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(isum.Targets) != 1 || isum.Components != 2 {
		t.Fatalf("import summary = %+v", isum)
	}

	got, err := getTargetByName(dst.w.db, "acme-web")
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"auth_credential": "git-token", "webhook_secret": "hook-secret",
		"service_state": `{"db":{"password":"pw-original"}}`,
	} {
		stored := map[string]string{"auth_credential": got.AuthCredential, "webhook_secret": got.WebhookSecret,
			"service_state": got.ServiceState}[field]
		if !strings.HasPrefix(stored, encPrefixV2) {
			t.Fatalf("%s not re-encrypted: %q", field, stored)
		}
		if plain, err := decryptCredential(stored, keyB); err != nil || plain != want {
			t.Fatalf("%s with key B = %q, %v; want %q", field, plain, err, want)
		}
		if _, err := decryptCredential(stored, keyA); err == nil {
			t.Fatalf("%s decrypts with the source key", field)
		}
	}
	var inputs map[string]string
	_ = json.Unmarshal([]byte(got.InputValues), &inputs)
	if inputs["MODE"] != "prod" {
		t.Fatalf("plain input changed: %q", inputs["MODE"])
	}
	if v, err := decryptCredential(inputs["API_KEY"], keyB); err != nil || v != "k-secret" {
		t.Fatalf("API_KEY with key B = %q, %v", v, err)
	}
	if _, err := decryptCredential(inputs["API_KEY"], keyA); err == nil {
		t.Fatal("API_KEY decrypts with the source key")
	}
	// The service reads it back exactly as before.
	state, err := dst.w.loadServiceState(got)
	if err != nil || state["db"].Password != "pw-original" {
		t.Fatalf("loadServiceState = %+v, %v", state, err)
	}

	var sec Secret
	if err := dst.w.db.Where("namespace = ? AND name = ?", acmeNS, "STRIPE").First(&sec).Error; err != nil {
		t.Fatal(err)
	}
	if v, err := decryptCredential(sec.Value, keyB); err != nil || v != "sk-live" {
		t.Fatalf("secret with key B = %q, %v", v, err)
	}
	if _, err := decryptCredential(sec.Value, keyA); err == nil {
		t.Fatal("secret decrypts with the source key")
	}
	if countRows(t, dst.w.db, &Secret{}) != 1 {
		t.Fatal("another account's secret travelled")
	}

	// Unchanged: what was deployed and how it went.
	if got.LastCommit != "abc1234" || got.LastBuildStatus != BuildStatusSuccess || got.LastBuildLog != "step 1/3\nok\n" {
		t.Fatalf("deploy state changed: commit=%q status=%q log=%q", got.LastCommit, got.LastBuildStatus, got.LastBuildLog)
	}
	// Reset: nothing deploys until someone says so, and no foreign lease.
	if !got.DeployPaused || got.QuotaHold != "frozen" || got.ClaimedBy != "" || got.ForceRebuild || got.RestoredAt != nil {
		t.Fatalf("imported row not held: paused=%v hold=%q claimed=%q force=%v", got.DeployPaused, got.QuotaHold, got.ClaimedBy, got.ForceRebuild)
	}

	var hist []DeployHistory
	dst.w.db.Order("id").Find(&hist)
	if len(hist) != 2 || hist[0].Revision != "aaa" || hist[1].Revision != "abc1234" {
		t.Fatalf("history = %+v", hist)
	}

	var pending []ImportedComponent
	dst.w.db.Order("seq").Find(&pending)
	if len(pending) != 2 || pending[0].Role != roleService || pending[1].Role != roleApp {
		t.Fatalf("pending = %+v, want service then app", pending)
	}
	if strings.Contains(pending[0].Spec, "pw-original") {
		t.Fatal("stored component spec holds the password in the clear")
	}
}

func TestMigrateImportSetsHoldWhenNone(t *testing.T) {
	src, _ := sourceNode(t)
	src.w.db.Model(&Target{}).Where("name = ?", "acme-web").Update("quota_hold", "")
	path, _ := exportTo(t, src)
	dst := destNode(t, keyB)
	if _, err := dst.Import(path, passphrase, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	got, _ := getTargetByName(dst.w.db, "acme-web")
	if got.QuotaHold != importHoldReason {
		t.Fatalf("quota_hold = %q, want %q", got.QuotaHold, importHoldReason)
	}
	// And it keeps the sweep away: dueTargets never hands it out.
	due, _ := dueTargets(dst.w.db, time.Now().Add(time.Hour), "")
	if len(due) != 0 {
		t.Fatalf("imported target is due: %+v", due)
	}
}

func TestMigrateExportRefusals(t *testing.T) {
	t.Run("stack-owned", func(t *testing.T) {
		src, _ := sourceNode(t)
		src.w.db.Model(&Target{}).Where("name = ?", "acme-web").Update("stack_name", "acme--prod")
		_, err := src.Export(context.Background(), "acme", passphrase, filepath.Join(t.TempDir(), "b"))
		if err == nil || !strings.Contains(err.Error(), "acme-web") || !strings.Contains(err.Error(), "stack") {
			t.Fatalf("err = %v, want a refusal naming the stack-owned target", err)
		}
	})
	t.Run("no targets", func(t *testing.T) {
		src, _ := sourceNode(t)
		_, err := src.Export(context.Background(), "globex", passphrase, filepath.Join(t.TempDir(), "b"))
		if err == nil || !strings.Contains(err.Error(), "no targets") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("undecryptable", func(t *testing.T) {
		src, _ := sourceNode(t)
		src.w.secretKey = "some-other-key"
		out := filepath.Join(t.TempDir(), "b")
		_, err := src.Export(context.Background(), "acme", passphrase, out)
		if err == nil || !strings.Contains(err.Error(), "acme-web") || !strings.Contains(err.Error(), "auth_credential") {
			t.Fatalf("err = %v, want one naming target and field", err)
		}
		if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
			t.Fatal("a failed export left a file behind")
		}
	})
	t.Run("bad slug and short passphrase", func(t *testing.T) {
		src, _ := sourceNode(t)
		if _, err := src.Export(context.Background(), "acme--prod", passphrase, filepath.Join(t.TempDir(), "b")); err == nil {
			t.Fatal("a qualified namespace was accepted as a slug")
		}
		if _, err := src.Export(context.Background(), "acme", "short", filepath.Join(t.TempDir(), "b")); err == nil {
			t.Fatal("a short passphrase was accepted")
		}
	})
}

func TestMigrateImportAllOrNothing(t *testing.T) {
	src, _ := sourceNode(t)
	path, _ := exportTo(t, src)

	for name, seed := range map[string]func(*Migrator){
		"existing target": func(m *Migrator) {
			m.w.db.Create(&Target{Name: "acme-web", ComponentName: "x", DeploySpec: `{"namespace":"globex--prod"}`})
		},
		"existing secret": func(m *Migrator) {
			m.w.db.Create(&Secret{Namespace: acmeNS, Name: "STRIPE", Value: "x"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			dst := destNode(t, keyB)
			seed(dst)
			beforeT, beforeS := countRows(t, dst.w.db, &Target{}), countRows(t, dst.w.db, &Secret{})
			_, err := dst.Import(path, passphrase, ImportOptions{})
			if err == nil || !strings.Contains(err.Error(), "already has") {
				t.Fatalf("err = %v, want a refusal", err)
			}
			if countRows(t, dst.w.db, &Target{}) != beforeT || countRows(t, dst.w.db, &Secret{}) != beforeS ||
				countRows(t, dst.w.db, &DeployHistory{}) != 0 || countRows(t, dst.w.db, &ImportedComponent{}) != 0 {
				t.Fatal("a refused import wrote something")
			}
		})
	}
}

func TestMigrateImportBadBundle(t *testing.T) {
	src, _ := sourceNode(t)
	path, _ := exportTo(t, src)
	raw, _ := os.ReadFile(path)

	nothingWritten := func(t *testing.T, dst *Migrator) {
		t.Helper()
		if countRows(t, dst.w.db, &Target{}) != 0 || countRows(t, dst.w.db, &Secret{}) != 0 {
			t.Fatal("a failed import wrote something")
		}
	}
	t.Run("wrong passphrase", func(t *testing.T) {
		dst := destNode(t, keyB)
		_, err := dst.Import(path, "the wrong passphrase!", ImportOptions{})
		if !errors.Is(err, errBundleOpen) {
			t.Fatalf("err = %v", err)
		}
		nothingWritten(t, dst)
	})
	for _, off := range []int{12, 20, bundleHeaderLen + 5, len(raw) - 1} {
		t.Run(fmt.Sprintf("tampered byte %d", off), func(t *testing.T) {
			bad := append([]byte(nil), raw...)
			bad[off] ^= 0x01
			p := filepath.Join(t.TempDir(), "bad")
			_ = os.WriteFile(p, bad, 0o600)
			dst := destNode(t, keyB)
			if _, err := dst.Import(p, passphrase, ImportOptions{}); err == nil {
				t.Fatal("a modified bundle was accepted")
			}
			nothingWritten(t, dst)
		})
	}
	t.Run("not a bundle", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "x")
		_ = os.WriteFile(p, []byte("hello"), 0o600)
		if _, err := destNode(t, keyB).Import(p, passphrase, ImportOptions{}); err == nil {
			t.Fatal("accepted")
		}
	})
}

func TestMigrateImportWithoutKey(t *testing.T) {
	src, _ := sourceNode(t)
	path, _ := exportTo(t, src)
	dst := destNode(t, "")
	if _, err := dst.Import(path, passphrase, ImportOptions{}); err == nil || !strings.Contains(err.Error(), "allow-plaintext") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if countRows(t, dst.w.db, &Target{}) != 0 {
		t.Fatal("wrote")
	}
	if _, err := dst.Import(path, passphrase, ImportOptions{AllowPlaintext: true}); err != nil {
		t.Fatal(err)
	}
	got, _ := getTargetByName(dst.w.db, "acme-web")
	if got.AuthCredential != "git-token" {
		t.Fatalf("plaintext import stored %q", got.AuthCredential)
	}
}

func TestMigrateImages(t *testing.T) {
	src, _ := sourceNode(t)
	refs, err := src.Images(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	// Every acme component, owned or not; never the look-alike account's.
	if strings.Join(refs, ",") != "postgres:16,stray:1,web:v1,web:v2" {
		t.Fatalf("images = %v", refs)
	}
}

func TestReadPassphrase(t *testing.T) {
	p, err := ReadPassphrase(strings.NewReader(passphrase+"\r\nsecond line"), "")
	if err != nil || p != passphrase {
		t.Fatalf("got %q, %v", p, err)
	}
	f := filepath.Join(t.TempDir(), "p")
	_ = os.WriteFile(f, []byte(passphrase+"\n"), 0o600)
	if p, err := ReadPassphrase(strings.NewReader("ignored"), f); err != nil || p != passphrase {
		t.Fatalf("file: %q, %v", p, err)
	}
	if _, err := ReadPassphrase(strings.NewReader("short\n"), ""); err == nil {
		t.Fatal("short passphrase accepted")
	}
}

// --- restore-imported --------------------------------------------------

// restoreNode imports the source bundle into a destination watcher with a
// fresh daemon behind it and serves its routes. The quota hold the import
// keeps is lifted, as the caller does before restoring.
func restoreNode(t *testing.T) (*Watcher, *restoreDaemon, *watcherclient.Client) {
	t.Helper()
	src, _ := sourceNode(t)
	path, _ := exportTo(t, src)
	dst := destNode(t, keyB)
	if _, err := dst.Import(path, passphrase, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	return restoreNodeFrom(t, dst)
}

// restoreNodeFrom serves an already imported destination.
func restoreNodeFrom(t *testing.T, dst *Migrator) (*Watcher, *restoreDaemon, *watcherclient.Client) {
	t.Helper()
	w := dst.w
	w.log = zap.NewNop()
	w.instanceID = "node-b/watcher"
	d := &restoreDaemon{}
	w.client = d.start(t)
	if err := w.db.Model(&Target{}).Where("name = ?", "acme-web").Update("quota_hold", "").Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	w.registerRoutes(r)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return w, d, watcherclient.New(srv.URL)
}

func TestRestoreImportedServicesFirstWithPreviousImage(t *testing.T) {
	w, d, wc := restoreNode(t)
	ctx := context.Background()

	tr, err := wc.GetTarget(ctx, "acme-web")
	if err != nil || !tr.RestorePending {
		t.Fatalf("restore_pending = %v, %v; want true", tr != nil && tr.RestorePending, err)
	}

	resp, err := wc.RestoreImported(ctx, "acme-web", true)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != watcherclient.RestoreStatusRestored || len(resp.Components) != 2 {
		t.Fatalf("resp = %+v", resp)
	}
	if len(d.deploys) != 2 || d.deploys[0].Name != "web-db" || d.deploys[1].Name != "web" {
		t.Fatalf("deploy order = %+v, want service then app", d.deploys)
	}
	app := d.deploys[1]
	if app.AdvertiseHost != "10.0.0.1" {
		t.Fatalf("app advertise_host = %q, want the source's 10.0.0.1", app.AdvertiseHost)
	}
	if app.Image != "web:v2" || app.PreviousImage != "web:v1" || app.DesiredState != "" ||
		len(app.Command) != 1 || app.Ports[0].HostPort != 19001 {
		t.Fatalf("app request = %+v", app)
	}
	if d.deploys[0].Env["POSTGRES_PASSWORD"] != "pw-original" {
		t.Fatal("service env did not carry its password")
	}
	// One group, recreated by name on this daemon and used by both.
	if len(d.groups) != 1 || d.groups[0].Name != "acme--prod-web" || app.GroupID != d.groups[0].ID || d.deploys[0].GroupID != app.GroupID {
		t.Fatalf("groups = %+v, app group %q", d.groups, app.GroupID)
	}

	got, _ := getTargetByName(w.db, "acme-web")
	if got.RestoredAt == nil || countRows(t, w.db, &ImportedComponent{}) != 0 {
		t.Fatal("success did not clear the pending specs")
	}
	if got.LastCommit != "abc1234" || got.BuildGeneration != 0 || countRows(t, w.db, &DeployHistory{}) != 2 {
		t.Fatal("restore recorded itself as a build")
	}
	if tr, _ := wc.GetTarget(ctx, "acme-web"); tr.RestorePending {
		t.Fatal("restore_pending still true")
	}

	// Again: the caller may re-run its steps.
	again, err := wc.RestoreImported(ctx, "acme-web", true)
	if err != nil || again.Status != watcherclient.RestoreStatusAlreadyRestored {
		t.Fatalf("second call = %+v, %v", again, err)
	}
	if len(d.deploys) != 2 {
		t.Fatal("second call deployed again")
	}
}

// start=false mirrors a stopped target on the source: stopping a target stops
// only its app, so the services come up running (and ready) and only the app is
// created stopped and never started.
func TestRestoreImportedStartFalse(t *testing.T) {
	_, d, wc := restoreNode(t)
	resp, err := wc.RestoreImported(context.Background(), "acme-web", false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"web-db": "", "web": "stopped"}
	for _, req := range d.deploys {
		if req.DesiredState != want[req.Name] {
			t.Fatalf("%s created with desired_state %q, want %q", req.Name, req.DesiredState, want[req.Name])
		}
	}
	for _, c := range resp.Components {
		ds, ph := "Running", "Running"
		if c.Name == "web" {
			ds, ph = "Stopped", "Exited"
		}
		if c.DesiredState != ds || c.Phase != ph {
			t.Fatalf("%s is %s/%s, want %s/%s", c.Name, c.DesiredState, c.Phase, ds, ph)
		}
	}
	if len(d.starts) != 0 {
		t.Fatalf("started %v", d.starts)
	}
}

func TestRestoreImportedPartialFailureRetry(t *testing.T) {
	w, d, wc := restoreNode(t)
	ctx := context.Background()
	d.failOnce = "web"

	_, err := wc.RestoreImported(ctx, "acme-web", true)
	if err == nil {
		t.Fatal("want the app's failure")
	}
	if countRows(t, w.db, &ImportedComponent{}) != 2 {
		t.Fatal("pending specs dropped on failure")
	}
	if tr, _ := wc.GetTarget(ctx, "acme-web"); !tr.RestorePending {
		t.Fatal("restore_pending false after a failure")
	}
	// Stop the service, to show a retry does not start what an earlier run
	// made (start=true creates; it does not start).
	d.mu.Lock()
	d.comps[0].Phase, d.comps[0].DesiredState = "Exited", "Stopped"
	d.mu.Unlock()

	resp, err := wc.RestoreImported(ctx, "acme-web", true)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(d.deploys) != 2 || d.deploys[1].Name != "web" {
		t.Fatalf("retry deploys = %+v, want only the app added", d.deploys)
	}
	if c := resp.Components[0]; c.Action != watcherclient.RestoreActionAlreadyPresent || c.DesiredState != "Stopped" {
		t.Fatalf("service = %+v, want already_present and still stopped", c)
	}
	if c := resp.Components[1]; c.Action != watcherclient.RestoreActionCreated {
		t.Fatalf("app = %+v", c)
	}
}

func TestRestoreImportedConflicts(t *testing.T) {
	t.Run("component that is not ours", func(t *testing.T) {
		w, d, wc := restoreNode(t)
		d.comps = []client.ComponentResponse{{ID: "x1", Namespace: acmeNS, Name: "web", Image: "web:v2", Phase: "Running"}}
		_, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if watcherclient.StatusCode(err) != http.StatusConflict {
			t.Fatalf("err = %v, want 409", err)
		}
		if len(d.deploys) != 0 || len(d.groups) != 0 || len(d.removes) != 0 {
			t.Fatal("a refused restore created or removed something")
		}
		if countRows(t, w.db, &ImportedComponent{}) != 2 {
			t.Fatal("pending specs touched")
		}
	})
	t.Run("ours but another image", func(t *testing.T) {
		w, d, wc := restoreNode(t)
		d.failOnce = "web"
		_, _ = wc.RestoreImported(context.Background(), "acme-web", true)
		// The service this restore created has since been replaced.
		d.mu.Lock()
		d.comps[0].Image = "postgres:17"
		d.mu.Unlock()
		_, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if watcherclient.StatusCode(err) != http.StatusConflict {
			t.Fatalf("err = %v, want 409", err)
		}
		if len(d.deploys) != 1 || countRows(t, w.db, &ImportedComponent{}) != 2 {
			t.Fatal("a refused retry changed something")
		}
	})
	t.Run("quota hold", func(t *testing.T) {
		w, d, wc := restoreNode(t)
		w.db.Model(&Target{}).Where("name = ?", "acme-web").Update("quota_hold", "over plan")
		_, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if watcherclient.StatusCode(err) != http.StatusConflict || len(d.deploys) != 0 {
			t.Fatalf("err = %v deploys=%d, want 409 and nothing", err, len(d.deploys))
		}
	})
	t.Run("never imported", func(t *testing.T) {
		w, _, wc := restoreNode(t)
		w.db.Create(&Target{Name: "plain", ComponentName: "plain", DeploySpec: `{"namespace":"globex--prod"}`})
		_, err := wc.RestoreImported(context.Background(), "plain", true)
		if watcherclient.StatusCode(err) != http.StatusConflict {
			t.Fatalf("err = %v, want 409", err)
		}
		if _, err := wc.RestoreImported(context.Background(), "nope", true); watcherclient.StatusCode(err) != http.StatusNotFound {
			t.Fatalf("unknown target: %v, want 404", err)
		}
	})
}

func TestImportedComponentsDeletedWithTarget(t *testing.T) {
	w, _, _ := restoreNode(t)
	if err := deleteTargetWithHistory(w.db, "acme-web"); err != nil {
		t.Fatal(err)
	}
	if countRows(t, w.db, &ImportedComponent{}) != 0 {
		t.Fatal("pending specs outlived their target")
	}

	// The stack path deletes them too.
	w.db.Create(&Target{Name: "s-p", ComponentName: "p", StackName: "s"})
	w.db.Create(&ImportedComponent{TargetName: "s-p", Spec: "{}"})
	if err := deleteStackTargetsWithHistory(w.db, "s"); err != nil {
		t.Fatal(err)
	}
	if countRows(t, w.db, &ImportedComponent{}) != 0 {
		t.Fatal("pending specs outlived their stack target")
	}
}

// The app is not created until its service is ready: a database that never
// comes up stops the restore before the app, and the restore can be retried.
func TestRestoreImportedWaitsForServices(t *testing.T) {
	w, d, wc := restoreNode(t)
	d.neverReady = "web-db"
	_, err := wc.RestoreImported(context.Background(), "acme-web", true)
	if err == nil || !strings.Contains(err.Error(), "gave up") {
		t.Fatalf("err = %v, want the service's failure", err)
	}
	if len(d.deploys) != 1 || d.deploys[0].Name != "web-db" {
		t.Fatalf("deploys = %+v, want only the service", d.deploys)
	}
	if countRows(t, w.db, &ImportedComponent{}) != 2 {
		t.Fatal("pending specs dropped")
	}
}

// A target exported while it was building must not stay "building" on the
// destination, where nothing will ever finish that build; and restore works.
func TestMigrateImportResetsBuilding(t *testing.T) {
	src, _ := sourceNode(t)
	src.w.db.Model(&Target{}).Where("name = ?", "acme-web").Update("last_build_status", BuildStatusBuilding)
	path, _ := exportTo(t, src)
	dst := destNode(t, keyB)
	if _, err := dst.Import(path, passphrase, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	got, _ := getTargetByName(dst.w.db, "acme-web")
	if got.LastBuildStatus != BuildStatusFailed || !strings.Contains(got.LastBuildError, "in progress") {
		t.Fatalf("status = %q error = %q", got.LastBuildStatus, got.LastBuildError)
	}
	_, _, wc := restoreNodeFrom(t, dst)
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); err != nil {
		t.Fatalf("restore after a mid-build export: %v", err)
	}
}

// The answer to a create that worked is lost: the retry recognises that
// component (attempt recorded, image and previous image match) instead of
// answering 409 forever, and creates nothing twice.
func TestRestoreImportedLostCreateAnswer(t *testing.T) {
	w, d, wc := restoreNode(t)
	d.loseOnce = "web"
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); err == nil {
		t.Fatal("want the lost answer as an error")
	}
	resp, err := wc.RestoreImported(context.Background(), "acme-web", true)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(d.comps) != 2 {
		t.Fatalf("components = %d, want 2 (nothing created twice)", len(d.comps))
	}
	if c := resp.Components[1]; c.Name != "web" || c.Action != watcherclient.RestoreActionAlreadyPresent {
		t.Fatalf("app = %+v, want already_present", c)
	}
	if resp.Status != watcherclient.RestoreStatusRestored || countRows(t, w.db, &ImportedComponent{}) != 0 {
		t.Fatal("retry did not finish the restore")
	}
}

// Without a recorded attempt, a same-named component with the same images is
// still somebody else's.
func TestRestoreImportedNoAdoptionWithoutAttempt(t *testing.T) {
	_, d, wc := restoreNode(t)
	d.comps = []client.ComponentResponse{{ID: "x1", Namespace: acmeNS, Name: "web", Image: "web:v2", PreviousImage: "web:v1", Phase: "Running"}}
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); watcherclient.StatusCode(err) != http.StatusConflict {
		t.Fatalf("err = %v, want 409", err)
	}
	if len(d.deploys) != 0 {
		t.Fatal("created something")
	}
}

func TestMigrateImportRefusesComponentOutsideTargetNamespace(t *testing.T) {
	for _, ns := range []string{"default", "globex--prod", "acme--staging"} {
		t.Run(ns, func(t *testing.T) {
			src, _ := sourceNode(t)
			b, _, err := src.buildBundle(context.Background(), "acme")
			if err != nil {
				t.Fatal(err)
			}
			b.Components[0].Component.Namespace = ns
			dst := destNode(t, keyB)
			if _, err := dst.importBundle(b, ImportOptions{}); err == nil || !strings.Contains(err.Error(), "namespace") {
				t.Fatalf("err = %v, want a namespace refusal", err)
			}
			if countRows(t, dst.w.db, &Target{}) != 0 {
				t.Fatal("wrote")
			}
		})
	}
}

func TestMigrateImportRefusesTwoTargetsOnOneComponent(t *testing.T) {
	src, _ := sourceNode(t)
	b, _, err := src.buildBundle(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	twin := bundleTarget{Columns: map[string]json.RawMessage{}, EncryptedInputs: b.Targets[0].EncryptedInputs}
	for k, v := range b.Targets[0].Columns {
		twin.Columns[k] = v
	}
	twin.Columns["Name"] = json.RawMessage(`"acme-web-2"`)
	b.Targets = append(b.Targets, twin)
	dst := destNode(t, keyB)
	if _, err := dst.importBundle(b, ImportOptions{}); err == nil || !strings.Contains(err.Error(), "both deploy") {
		t.Fatalf("err = %v", err)
	}
	if countRows(t, dst.w.db, &Target{}) != 0 {
		t.Fatal("wrote")
	}
}

func TestMigrateBundleRefusesFewIterations(t *testing.T) {
	src, _ := sourceNode(t)
	saved := pbkdf2Iterations
	pbkdf2Iterations = saved / 2
	path, _ := exportTo(t, src)
	pbkdf2Iterations = saved
	_, err := destNode(t, keyB).Import(path, passphrase, ImportOptions{})
	if err == nil || !strings.Contains(err.Error(), "iterations") {
		t.Fatalf("err = %v, want a refusal of the weak derivation", err)
	}
}

// Every database read of an export runs in one transaction, so the bundle is
// one snapshot even while the service writes.
func TestMigrateExportReadsInOneTransaction(t *testing.T) {
	src, _ := sourceNode(t)
	var outside []string
	if err := src.w.db.Callback().Query().Before("gorm:query").Register("test:intx", func(d *gorm.DB) {
		if _, ok := d.Statement.ConnPool.(*sql.Tx); !ok {
			outside = append(outside, d.Statement.Table)
		}
	}); err != nil {
		t.Fatal(err)
	}
	exportTo(t, src)
	if len(outside) != 0 {
		t.Fatalf("queries outside the read transaction: %v", outside)
	}
}

// An attempt recorded is not enough: a same-named component built on a
// different previous image is not the one the lost call made.
func TestRestoreImportedNoAdoptionOnOtherPreviousImage(t *testing.T) {
	w, d, wc := restoreNode(t)
	w.db.Model(&ImportedComponent{}).Where("name = ?", "web").Update("create_attempted", true)
	d.comps = []client.ComponentResponse{{ID: "x1", Namespace: acmeNS, Name: "web", Image: "web:v2", PreviousImage: "web:v0", Phase: "Running"}}
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); watcherclient.StatusCode(err) != http.StatusConflict {
		t.Fatalf("err = %v, want 409", err)
	}
	if len(d.deploys) != 0 {
		t.Fatal("created something")
	}
}

// The image half of adoption: attempt recorded and previous image matching are
// not enough when the image differs.
func TestRestoreImportedNoAdoptionOnOtherImage(t *testing.T) {
	w, d, wc := restoreNode(t)
	w.db.Model(&ImportedComponent{}).Where("name = ?", "web").Update("create_attempted", true)
	d.comps = []client.ComponentResponse{{ID: "x1", Namespace: acmeNS, Name: "web", Image: "web:v3", PreviousImage: "web:v1", Phase: "Running"}}
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); watcherclient.StatusCode(err) != http.StatusConflict {
		t.Fatalf("err = %v, want 409", err)
	}
	if len(d.deploys) != 0 {
		t.Fatal("created something")
	}
}

// An adopted component's id is recorded, so a later retry knows it by id.
func TestRestoreImportedAdoptionRecordsID(t *testing.T) {
	w, d, wc := restoreNode(t)
	ctx := context.Background()
	d.loseOnce = "web-db"
	if _, err := wc.RestoreImported(ctx, "acme-web", true); err == nil {
		t.Fatal("want the lost answer as an error")
	}
	d.failOnce = "web"
	if _, err := wc.RestoreImported(ctx, "acme-web", true); err == nil {
		t.Fatal("want the app's failure")
	}
	var row ImportedComponent
	if err := w.db.Where("name = ?", "web-db").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.CreatedComponentID == "" || row.CreatedComponentID != d.comps[0].ID {
		t.Fatalf("created_component_id = %q, want %q", row.CreatedComponentID, d.comps[0].ID)
	}
}

// A row that says building, with the claim held by this watcher, is not
// refused: the handler holds the target's lock and claim, so no build of it
// is running (a stale "building" must not block restore forever).
func TestRestoreImportedNotRefusedByStaleBuilding(t *testing.T) {
	w, _, wc := restoreNode(t)
	w.db.Model(&Target{}).Where("name = ?", "acme-web").Updates(map[string]any{
		"last_build_status": BuildStatusBuilding,
		"claimed_by":        w.instanceID,
		"claimed_until":     time.Now().Add(time.Hour),
	})
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); err != nil {
		t.Fatalf("restore: %v", err)
	}
}

// A build and deploy that succeeds on an imported target put its component on
// this node by another road (control-plane rebuild instead of restore), so the
// imported specs are retired: restore_pending turns false and a later restore
// is the already-restored no-op. A failed build retires nothing.
func TestBuildSuccessRetiresImportedComponents(t *testing.T) {
	for _, tc := range []struct {
		name    string
		succeed func(w *Watcher, tr *Target) error
	}{
		{"source build", func(w *Watcher, tr *Target) error { return w.recordSuccess(tr, "def5678") }},
		{"image deploy", func(w *Watcher, tr *Target) error { return w.recordImageSuccess(tr, "", "sha256:feed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, d, wc := restoreNode(t)
			ctx := context.Background()
			tr, err := getTargetByName(w.db, "acme-web")
			if err != nil {
				t.Fatal(err)
			}

			w.recordFailure(tr, errors.New("build broke"))
			if got, _ := wc.GetTarget(ctx, "acme-web"); !got.RestorePending {
				t.Fatal("a failed build cleared restore_pending")
			}
			if countRows(t, w.db, &ImportedComponent{}) != 2 {
				t.Fatal("a failed build dropped the pending specs")
			}

			if err := tc.succeed(w, tr); err != nil {
				t.Fatal(err)
			}
			if countRows(t, w.db, &ImportedComponent{}) != 0 {
				t.Fatal("pending specs left after a successful deploy")
			}
			if got, _ := wc.GetTarget(ctx, "acme-web"); got.RestorePending {
				t.Fatal("restore_pending still true after a successful deploy")
			}
			resp, err := wc.RestoreImported(ctx, "acme-web", true)
			if err != nil || resp.Status != watcherclient.RestoreStatusAlreadyRestored {
				t.Fatalf("restore after the deploy = %+v, %v; want already_restored", resp, err)
			}
			if len(d.deploys) != 0 {
				t.Fatalf("restore created %+v over the deployed version", d.deploys)
			}
		})
	}
}

// A target that was never imported is untouched by a successful build:
// restore-imported keeps refusing it as never imported.
func TestBuildSuccessLeavesNeverImportedAlone(t *testing.T) {
	w, _, wc := restoreNode(t)
	tr, _ := getTargetByName(w.db, "acme-web")
	if err := w.db.Where("target_name = ?", tr.Name).Delete(&ImportedComponent{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.recordSuccess(tr, "def5678"); err != nil {
		t.Fatal(err)
	}
	if got, _ := getTargetByName(w.db, "acme-web"); got.RestoredAt != nil {
		t.Fatal("restored_at set on a target with nothing imported")
	}
	_, err := wc.RestoreImported(context.Background(), "acme-web", true)
	if watcherclient.StatusCode(err) != http.StatusConflict {
		t.Fatalf("err = %v, want the never-imported 409", err)
	}
}

// A port the source daemon chose goes back as auto with its number as a
// preference; a pinned port goes back exactly as it was.
func TestRestoreImportedAutoPortIsAPreference(t *testing.T) {
	_, d, wc := restoreNode(t)
	if _, err := wc.RestoreImported(context.Background(), "acme-web", true); err != nil {
		t.Fatal(err)
	}
	app := d.deploys[1]
	if app.Name != "web" || len(app.Ports) != 2 {
		t.Fatalf("app request = %+v", app)
	}
	if p := app.Ports[0]; p != (client.PortSpec{ContainerPort: 8080, HostPort: 19001, AutoHost: true}) {
		t.Errorf("auto-assigned port sent as %+v, want auto with 19001 preferred", p)
	}
	if p := app.Ports[1]; p != (client.PortSpec{ContainerPort: 9090, HostPort: 19500}) {
		t.Errorf("pinned port sent as %+v, want 19500 exactly", p)
	}
}

// A create cut off while qooqd was making it leaves a Failed component with
// no container. A retry must not call that already present: it removes it
// and creates it again. Covers both ways a component is recognised as ours.
func TestRestoreImportedRecreatesComponentWithoutContainer(t *testing.T) {
	t.Run("adopted after a lost answer", func(t *testing.T) {
		w, d, wc := restoreNode(t)
		d.noContainer = "web-db"
		if _, err := wc.RestoreImported(context.Background(), "acme-web", true); err == nil {
			t.Fatal("want the interrupted create as an error")
		}
		broken := d.comps[0].ID
		resp, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		if len(d.removes) != 1 || d.removes[0] != broken {
			t.Fatalf("removes = %v, want only %s", d.removes, broken)
		}
		if c := resp.Components[0]; c.Name != "web-db" || c.Action != watcherclient.RestoreActionCreated || c.Phase != "Running" || c.ID == broken {
			t.Fatalf("service = %+v, want created again and running", c)
		}
		if len(d.comps) != 2 || countRows(t, w.db, &ImportedComponent{}) != 0 {
			t.Fatalf("components = %+v", d.comps)
		}
	})
	t.Run("recorded id", func(t *testing.T) {
		_, d, wc := restoreNode(t)
		d.failOnce = "web"
		if _, err := wc.RestoreImported(context.Background(), "acme-web", true); err == nil {
			t.Fatal("want the app's failure")
		}
		d.mu.Lock()
		svc := d.comps[0].ID
		d.comps[0].ContainerID, d.comps[0].Phase = "", "Failed"
		d.mu.Unlock()
		resp, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		if len(d.removes) != 1 || d.removes[0] != svc || resp.Components[0].Action != watcherclient.RestoreActionCreated {
			t.Fatalf("removes = %v, service = %+v", d.removes, resp.Components[0])
		}
	})
	t.Run("remove failure is retryable", func(t *testing.T) {
		w, d, wc := restoreNode(t)
		d.noContainer = "web-db"
		_, _ = wc.RestoreImported(context.Background(), "acme-web", true)
		d.failRemove = d.comps[0].ID
		_, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if watcherclient.StatusCode(err) != http.StatusBadGateway {
			t.Fatalf("err = %v, want 502", err)
		}
		if len(d.deploys) != 1 || countRows(t, w.db, &ImportedComponent{}) != 2 {
			t.Fatal("a failed remove went on to create")
		}
	})
	t.Run("pending without a container is left to finish", func(t *testing.T) {
		_, d, wc := restoreNode(t)
		d.noContainer = "web-db"
		_, _ = wc.RestoreImported(context.Background(), "acme-web", true)
		d.mu.Lock()
		d.comps[0].Phase = "Pending"
		d.mu.Unlock()
		resp, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		if len(d.removes) != 0 {
			t.Fatalf("removed a component qooqd is still creating: %v", d.removes)
		}
		if c := resp.Components[0]; c.Name != "web-db" || c.Action != watcherclient.RestoreActionAlreadyPresent {
			t.Fatalf("service = %+v, want already_present", c)
		}
	})
	t.Run("conflict without a container is not removed", func(t *testing.T) {
		_, d, wc := restoreNode(t)
		d.comps = []client.ComponentResponse{{ID: "x1", Namespace: acmeNS, Name: "web-db", Image: "postgres:16", Phase: "Failed"}}
		_, err := wc.RestoreImported(context.Background(), "acme-web", true)
		if watcherclient.StatusCode(err) != http.StatusConflict {
			t.Fatalf("err = %v, want 409", err)
		}
		if len(d.removes) != 0 || len(d.deploys) != 0 {
			t.Fatalf("removes=%v deploys=%d, want nothing touched", d.removes, len(d.deploys))
		}
	})
}
