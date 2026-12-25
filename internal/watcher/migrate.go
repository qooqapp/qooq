package watcher

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/spf13/viper"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/qooqapp/qooq/internal/version"
	"github.com/qooqapp/qooq/pkg/client"
	"github.com/qooqapp/qooq/pkg/tenancy"
)

// Moving one account's watcher state to another node.
//
// Everything that can be read over HTTP can already be moved over HTTP. What
// cannot is exactly what this exists for: the secret-bearing columns (service
// passwords, clone credentials, input values, namespace secrets) are never
// returned by any endpoint, and they are encrypted under this node's
// secret.key, which the destination does not share. Without the service
// password the destination refuses to deploy onto the database data that was
// copied over (resolveService), so the state has to travel with them.
//
// So it travels as a node-local command, not an endpoint: an endpoint that
// returns every secret of an account is one stolen token away from a
// credential dump, and the person running a migration already has a shell on
// both machines. The bundle is encrypted under a passphrase the operator
// chooses, decrypted on the source with the source key and re-encrypted on the
// destination with the destination key — the two keys never meet.
//
// Bundle format (version 1), all integers big-endian:
//
//	offset  size  field
//	0       8     magic "QOOQMIGR"
//	8       2     format version (1)
//	10      4     PBKDF2-HMAC-SHA256 iteration count
//	14      16    salt
//	30      12    AES-GCM nonce
//	42      ...   AES-256-GCM ciphertext of gzip(JSON migrationBundle), with
//	              the 42 header bytes as additional data, so a changed header
//	              fails authentication like a changed body does.
//
// key = PBKDF2-HMAC-SHA256(passphrase, salt, iterations, 32), the same
// derivation crypto.go uses for credentials at rest. The JSON carries its own
// format_version too, so the payload stays self-describing once decrypted.

const (
	bundleMagic         = "QOOQMIGR"
	bundleFormatVersion = 1
	bundleHeaderLen     = 8 + 2 + 4 + saltLen + 12

	// minPassphraseLen: the bundle holds every secret of an account and will
	// sit on disk and cross a network; a short passphrase is the weak point.
	minPassphraseLen = 16

	// maxBundleIterations bounds the cost a bundle header can ask for, so a
	// damaged or hostile file cannot make import spin for hours.
	maxBundleIterations = 10_000_000

	// maxBundleBytes bounds what import will read and inflate. Build logs are
	// the bulk (capped per target by the daemon), so this is generous.
	maxBundleBytes = 1 << 30

	// importHoldReason is the quota hold an imported target carries when it
	// had none: nothing may deploy it until whoever runs the migration has
	// switched over and lifts the hold.
	importHoldReason = "migrating"

	roleService = "service"
	roleApp     = "app"
)

// migrationBundle is the decrypted content of a bundle.
type migrationBundle struct {
	FormatVersion int       `json:"format_version"`
	CreatedAt     time.Time `json:"created_at"`
	SourceVersion string    `json:"source_version"`
	Account       string    `json:"account"`

	Targets    []bundleTarget    `json:"targets"`
	Secrets    []bundleSecret    `json:"secrets,omitempty"`
	History    []DeployHistory   `json:"history,omitempty"`
	Components []bundleComponent `json:"components,omitempty"`
}

// bundleTarget is one targets row. Columns is every exported field of Target
// by Go field name — reflected rather than listed, so a column added to Target
// later travels without anyone remembering to add it here. The secret columns
// are in it decrypted; EncryptedInputs names the input values that were
// encrypted at the source, so the destination encrypts exactly those again.
type bundleTarget struct {
	Columns         map[string]json.RawMessage `json:"columns"`
	EncryptedInputs []string                   `json:"encrypted_inputs,omitempty"`
}

type bundleSecret struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Value     string `json:"value"`
}

// bundleComponent is one qooqd component a target owns, as the source daemon
// reported it (image, previous image and desired state included). GroupName
// replaces the group id, which only means something on the source daemon.
type bundleComponent struct {
	Target    string                   `json:"target"`
	Role      string                   `json:"role"`
	GroupName string                   `json:"group_name,omitempty"`
	Component client.ComponentResponse `json:"component"`
}

// ImportedComponent is a component spec an import brought along, waiting for
// POST /v1/targets/{name}/restore-imported to recreate it on this node.
// Deleted with its target (deleteTargetWithHistory), and by a restore that
// succeeds.
type ImportedComponent struct {
	ID         uint   `gorm:"primaryKey"`
	TargetName string `gorm:"not null;index"`
	// Seq is the order to recreate in: services first, then the app.
	Seq       int    `gorm:"not null;default:0"`
	Role      string `gorm:"not null;default:''"`
	Namespace string `gorm:"not null;default:''"`
	Name      string `gorm:"not null;default:''"`
	Image     string `gorm:"not null;default:''"`
	GroupName string `gorm:"not null;default:''"`
	// Spec is the bundleComponent's ComponentResponse as JSON, encrypted like
	// any other credential: its env carries the service passwords and input
	// values in the clear.
	Spec string `gorm:"type:text;not null"`
	// CreatedComponentID is the qooqd id a restore created for this row, set
	// the moment it is created. A retry after a partial failure skips exactly
	// the components this restore made, and nothing it did not.
	CreatedComponentID string `gorm:"not null;default:''"`
	// CreateAttempted is set just before the create call. If the answer is
	// lost (a timeout, or recording CreatedComponentID failed) the component
	// may exist with no id recorded; a retry adopts it only when this is set
	// and it matches the stored spec exactly (see restore.go).
	CreateAttempted bool `gorm:"not null;default:false"`
}

// watcherModels is every table the watcher owns, for AutoMigrate. One list, so
// the service and the migrate command cannot disagree about the schema.
func watcherModels() []any {
	return []any{&Target{}, &Stack{}, &Secret{}, &DeployHistory{}, &ImportedComponent{}}
}

func deleteImportedComponents(db *gorm.DB, names ...string) error {
	if len(names) == 0 {
		return nil
	}
	return db.Where("target_name IN ?", names).Delete(&ImportedComponent{}).Error
}

// MigrateConfig is what the migrate command needs from the watcher's own
// configuration: the database it reads, the key its secrets are under, and the
// daemon its components run on.
type MigrateConfig struct {
	DB         *gorm.DB
	SecretKey  string
	QooqdAddr  string
	QooqdToken string
	// Stderr receives the human summary; never a secret value.
	Stderr io.Writer
}

// MigrateConfigFromViper reads the same keys the service reads at start
// (OnStart), with the same defaults, so a command run beside the service
// addresses the same key and daemon.
func MigrateConfigFromViper(db *gorm.DB, stderr io.Writer) MigrateConfig {
	addr := viper.GetString(configQooqdAddr)
	if addr == "" {
		addr = defaultQooqdAddr
	}
	return MigrateConfig{
		DB:         db,
		SecretKey:  viper.GetString(configSecretKey),
		QooqdAddr:  addr,
		QooqdToken: viper.GetString(configQooqdToken),
		Stderr:     stderr,
	}
}

// Migrator runs migrate subcommands against one watcher's state. It is a
// Watcher with only what these commands touch, so they reuse the same
// decryption and component lookup as the service rather than a copy of them.
//
// It never takes the instance id or its lock (instanceid.go): those belong to
// the service, and a command run beside it must not look like a second watcher.
type Migrator struct {
	w      *Watcher
	stderr io.Writer
}

// NewMigrator wires a Migrator and brings the schema up to date (the same
// AutoMigrate the service runs at start; idempotent).
func NewMigrator(cfg MigrateConfig) (*Migrator, error) {
	if cfg.DB == nil {
		return nil, errors.New("migrate: no database")
	}
	if err := cfg.DB.AutoMigrate(watcherModels()...); err != nil {
		return nil, fmt.Errorf("migrate: automigrate: %w", err)
	}
	w := &Watcher{db: cfg.DB, secretKey: cfg.SecretKey, log: zap.NewNop()}
	if cfg.QooqdAddr != "" {
		var opts []client.Option
		if cfg.QooqdToken != "" {
			opts = append(opts, client.WithToken(cfg.QooqdToken))
		}
		w.client = client.New(cfg.QooqdAddr, opts...)
	}
	stderr := cfg.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	return &Migrator{w: w, stderr: stderr}, nil
}

// checkAccountSlug refuses a slug that is not one half of a tenancy name. The
// round trip through pkg/tenancy is the test, so the rule lives in one place.
func checkAccountSlug(slug string) error {
	if slug == "" {
		return errors.New("--account is required")
	}
	acct, _, ok := tenancy.Split(tenancy.Join(slug, "x"))
	if !ok || acct != slug {
		return fmt.Errorf("%q is not an account slug", slug)
	}
	return nil
}

// inAccount reports whether a namespace belongs to the account. By split,
// never by prefix: "acme" must not claim "acme-corp--prod".
func inAccount(namespace, slug string) bool {
	acct, _, ok := tenancy.Split(namespace)
	return ok && acct == slug
}

// readAccountRows reads the account's targets, namespace secrets (every
// namespace of the account, not only the ones a target uses today — a secret
// set ahead of a deploy is still the account's) and the targets' deploy
// history, all in one read transaction: the service may be running, and a
// target deleted or rebuilt between two separate reads would leave the bundle
// with history for a row it does not carry, or a row newer than its history.
func (m *Migrator) readAccountRows(slug string) (targets []Target, secrets []Secret, history []DeployHistory, err error) {
	err = m.w.db.Transaction(func(tx *gorm.DB) error {
		all, err := listTargets(tx)
		if err != nil {
			return fmt.Errorf("list targets: %w", err)
		}
		names := []string{}
		for _, t := range all {
			if inAccount(namespaceOf(&t), slug) {
				targets = append(targets, t)
				names = append(names, t.Name)
			}
		}
		var allSecrets []Secret
		if err := tx.Order("namespace").Order("name").Find(&allSecrets).Error; err != nil {
			return fmt.Errorf("list secrets: %w", err)
		}
		for _, s := range allSecrets {
			if inAccount(s.Namespace, slug) {
				secrets = append(secrets, s)
			}
		}
		if len(names) > 0 {
			if err := tx.Where("target_name IN ?", names).Order("id").Find(&history).Error; err != nil {
				return fmt.Errorf("list deploy history: %w", err)
			}
		}
		return nil
	}, snapshotTxOptions(m.w.db))
	return targets, secrets, history, err
}

// snapshotTxOptions asks for one snapshot across several reads. Postgres's
// default (read committed) takes a new snapshot per statement, so it needs
// repeatable read; a sqlite read transaction in WAL mode already reads one
// snapshot (the driver ignores the isolation level, so none is asked of it).
func snapshotTxOptions(db *gorm.DB) *sql.TxOptions {
	if db.Dialector.Name() == "postgres" {
		return &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	return &sql.TxOptions{ReadOnly: true}
}

// accountComponents lists the daemon's live components in the account's
// namespaces.
func (m *Migrator) accountComponents(ctx context.Context, slug string) ([]client.ComponentResponse, error) {
	if m.w.client == nil {
		return nil, errNoDaemon
	}
	comps, err := m.w.client.ListComponents(ctx)
	if err != nil {
		return nil, fmt.Errorf("list components: %w", err)
	}
	var out []client.ComponentResponse
	for _, c := range comps {
		if c.Phase != "Removed" && inAccount(c.Namespace, slug) {
			out = append(out, c)
		}
	}
	return out, nil
}

// Images returns every image ref the account's components use on this node —
// the current image and the previous one, deduplicated and sorted. What a
// move script saves before the export, so the destination can start without
// building and can still roll back.
func (m *Migrator) Images(ctx context.Context, slug string) ([]string, error) {
	if err := checkAccountSlug(slug); err != nil {
		return nil, err
	}
	comps, err := m.accountComponents(ctx, slug)
	if err != nil {
		return nil, err
	}
	return imagesOf(comps), nil
}

func imagesOf(comps []client.ComponentResponse) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range comps {
		for _, ref := range []string{c.Image, c.PreviousImage} {
			if ref != "" && !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ExportSummary is what an export reports; it carries no secret values.
type ExportSummary struct {
	Targets    int
	Secrets    int
	History    int
	Components int
	Images     []string
	// Skipped are components in the account's namespaces that no target owns,
	// as namespace/name. They are not in the bundle.
	Skipped []string
}

// Export writes the account's bundle to out.
func (m *Migrator) Export(ctx context.Context, slug, passphrase, out string) (*ExportSummary, error) {
	if err := checkAccountSlug(slug); err != nil {
		return nil, err
	}
	if err := checkPassphrase(passphrase); err != nil {
		return nil, err
	}
	b, sum, err := m.buildBundle(ctx, slug)
	if err != nil {
		return nil, err
	}
	data, err := sealBundle(b, passphrase)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(out, data, 0o600); err != nil {
		return nil, err
	}
	return sum, nil
}

func checkPassphrase(p string) error {
	if len(p) < minPassphraseLen {
		return fmt.Errorf("the passphrase must be at least %d characters", minPassphraseLen)
	}
	return nil
}

func (m *Migrator) buildBundle(ctx context.Context, slug string) (*migrationBundle, *ExportSummary, error) {
	targets, secrets, history, err := m.readAccountRows(slug)
	if err != nil {
		return nil, nil, err
	}
	if len(targets) == 0 {
		return nil, nil, fmt.Errorf("account %q has no targets on this watcher", slug)
	}
	// A stack decides when its projects deploy and owns rows of its own
	// (stacks, with a credential); moving only its projects would leave them
	// owned by a stack that is not there.
	var stacked []string
	for _, t := range targets {
		if t.StackName != "" {
			stacked = append(stacked, fmt.Sprintf("%s (stack %s)", t.Name, t.StackName))
		}
	}
	if len(stacked) > 0 {
		return nil, nil, fmt.Errorf("refusing to export: these targets belong to a stack, which migrate does not move: %s",
			strings.Join(stacked, ", "))
	}

	b := &migrationBundle{
		FormatVersion: bundleFormatVersion,
		CreatedAt:     time.Now().UTC(),
		SourceVersion: version.String(),
		Account:       slug,
		History:       history,
	}
	for i := range targets {
		bt, err := m.exportTarget(&targets[i])
		if err != nil {
			return nil, nil, err
		}
		b.Targets = append(b.Targets, bt)
	}
	for _, s := range secrets {
		plain, err := decryptCredential(s.Value, m.w.secretKey)
		if err != nil {
			return nil, nil, fmt.Errorf("secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		b.Secrets = append(b.Secrets, bundleSecret{Namespace: s.Namespace, Name: s.Name, Value: plain})
	}

	comps, skipped, err := m.exportComponents(ctx, slug, targets)
	if err != nil {
		return nil, nil, err
	}
	b.Components = comps

	sum := &ExportSummary{
		Targets: len(b.Targets), Secrets: len(b.Secrets), History: len(b.History),
		Components: len(b.Components), Skipped: skipped,
	}
	var exported []client.ComponentResponse
	for _, c := range comps {
		exported = append(exported, c.Component)
	}
	sum.Images = imagesOf(exported)
	return b, sum, nil
}

// exportTarget decrypts a row's secret columns with this node's key. A value
// that will not decrypt fails the export, naming the target and the field:
// dropping it would lose the only copy, and shipping ciphertext would hand the
// destination something no key it has can open.
func (m *Migrator) exportTarget(t *Target) (bundleTarget, error) {
	row := *t
	fail := func(field string, err error) (bundleTarget, error) {
		return bundleTarget{}, fmt.Errorf("target %s: %s: %w", t.Name, field, err)
	}
	var err error
	if row.AuthCredential, err = decryptCredential(t.AuthCredential, m.w.secretKey); err != nil {
		return fail("auth_credential", err)
	}
	if row.WebhookSecret, err = decryptCredential(t.WebhookSecret, m.w.secretKey); err != nil {
		return fail("webhook_secret", err)
	}
	if row.ServiceState, err = decryptCredential(t.ServiceState, m.w.secretKey); err != nil {
		return fail("service_state", err)
	}
	var encryptedInputs []string
	if strings.TrimSpace(t.InputValues) != "" {
		var stored map[string]string
		if err := json.Unmarshal([]byte(t.InputValues), &stored); err != nil {
			return fail("input_values", err)
		}
		plain := make(map[string]string, len(stored))
		for name, raw := range stored {
			v, err := decryptCredential(raw, m.w.secretKey)
			if err != nil {
				return fail("input_values."+name, err)
			}
			if isEncrypted(raw) {
				encryptedInputs = append(encryptedInputs, name)
			}
			plain[name] = v
		}
		data, err := json.Marshal(plain)
		if err != nil {
			return fail("input_values", err)
		}
		row.InputValues = string(data)
	}
	sort.Strings(encryptedInputs)

	cols, err := targetColumns(&row)
	if err != nil {
		return fail("encode", err)
	}
	// Belt and braces: a column encrypted by something added after this was
	// written would otherwise travel as ciphertext nobody can read.
	for name, raw := range cols {
		var s string
		if json.Unmarshal(raw, &s) == nil && isEncrypted(s) {
			return fail(name, errors.New("holds an encrypted value migrate does not know how to decrypt"))
		}
	}
	return bundleTarget{Columns: cols, EncryptedInputs: encryptedInputs}, nil
}

// exportComponents collects each target's app and service components from
// the daemon, and names the account's components no target owns.
func (m *Migrator) exportComponents(ctx context.Context, slug string, targets []Target) ([]bundleComponent, []string, error) {
	comps, err := m.accountComponents(ctx, slug)
	if err != nil {
		return nil, nil, err
	}
	groups, err := m.w.client.ListGroups(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list groups: %w", err)
	}
	groupNames := map[string]string{}
	for _, g := range groups {
		groupNames[g.ID] = g.Name
	}
	find := func(ns, name string) *client.ComponentResponse {
		for i := range comps {
			if comps[i].Namespace == ns && comps[i].Name == name {
				return &comps[i]
			}
		}
		return nil
	}

	owned := map[string]bool{}
	var out []bundleComponent
	add := func(t *Target, role string, c *client.ComponentResponse) {
		key := c.Namespace + "/" + c.Name
		if owned[key] {
			return
		}
		owned[key] = true
		bc := bundleComponent{Target: t.Name, Role: role, GroupName: groupNames[c.GroupID], Component: *c}
		bc.Component.GroupID = ""
		out = append(out, bc)
	}
	for i := range targets {
		t := &targets[i]
		ns := m.w.targetNamespace(t)
		if topo := t.topologyForResponse(); topo != nil {
			for _, s := range topo.Services {
				if c := find(ns, s.Component); c != nil {
					add(t, roleService, c)
				}
			}
		}
		if c := find(ns, t.ComponentName); c != nil {
			add(t, roleApp, c)
		}
	}
	var skipped []string
	for _, c := range comps {
		if key := c.Namespace + "/" + c.Name; !owned[key] {
			skipped = append(skipped, key)
		}
	}
	sort.Strings(skipped)
	return out, skipped, nil
}

// targetColumns encodes every exported field of a Target by name.
func targetColumns(t *Target) (map[string]json.RawMessage, error) {
	v := reflect.ValueOf(t).Elem()
	typ := v.Type()
	out := make(map[string]json.RawMessage, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() || f.Name == "ID" {
			continue
		}
		raw, err := json.Marshal(v.Field(i).Interface())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		out[f.Name] = raw
	}
	return out, nil
}

// targetFromColumns is the inverse. A column this watcher does not have is an
// error: the bundle came from a newer watcher, and silently dropping a field
// is how a migrated target ends up subtly different from the original.
func targetFromColumns(cols map[string]json.RawMessage) (Target, error) {
	var t Target
	v := reflect.ValueOf(&t).Elem()
	for name, raw := range cols {
		f, ok := v.Type().FieldByName(name)
		if !ok || !f.IsExported() || name == "ID" {
			return t, fmt.Errorf("unknown target column %q (bundle from a newer watcher?)", name)
		}
		if err := json.Unmarshal(raw, v.FieldByName(name).Addr().Interface()); err != nil {
			return t, fmt.Errorf("target column %s: %w", name, err)
		}
	}
	return t, nil
}

// sealBundle encrypts a bundle under passphrase (format in the file comment).
func sealBundle(b *migrationBundle, passphrase string) ([]byte, error) {
	var plain bytes.Buffer
	zw := gzip.NewWriter(&plain)
	if err := json.NewEncoder(zw).Encode(b); err != nil {
		return nil, fmt.Errorf("encode bundle: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("compress bundle: %w", err)
	}

	header := make([]byte, bundleHeaderLen)
	copy(header, bundleMagic)
	binary.BigEndian.PutUint16(header[8:], bundleFormatVersion)
	binary.BigEndian.PutUint32(header[10:], uint32(pbkdf2Iterations))
	salt := header[14 : 14+saltLen]
	nonce := header[14+saltLen:]
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, pbkdf2Iterations, keyLen)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(header, nonce, plain.Bytes(), header), nil
}

// errBundleOpen covers every way a bundle fails to open after its header
// parsed: a wrong passphrase and a modified file are indistinguishable to
// AES-GCM, and saying which would only help someone guessing.
var errBundleOpen = errors.New("cannot open the bundle: wrong passphrase, or the file was modified or damaged")

// openBundle decrypts and decodes a bundle.
func openBundle(data []byte, passphrase string) (*migrationBundle, error) {
	if len(data) < bundleHeaderLen || string(data[:8]) != bundleMagic {
		return nil, errors.New("not a qooq migration bundle")
	}
	header := data[:bundleHeaderLen]
	if v := binary.BigEndian.Uint16(header[8:]); v != bundleFormatVersion {
		return nil, fmt.Errorf("bundle format version %d is not supported (this watcher reads %d)", v, bundleFormatVersion)
	}
	iter := binary.BigEndian.Uint32(header[10:])
	// Never fewer than the writer uses: the count is in the file, and a
	// bundle re-sealed with a cheap derivation is one an offline guesser can
	// work through quickly. (The header is authenticated, but only by a key
	// derived with this very count.)
	if iter < uint32(pbkdf2Iterations) || iter > maxBundleIterations {
		return nil, fmt.Errorf("bundle key derivation uses %d iterations; this watcher requires between %d and %d",
			iter, pbkdf2Iterations, maxBundleIterations)
	}
	salt := header[14 : 14+saltLen]
	nonce := header[14+saltLen:]
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, int(iter), keyLen)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, data[bundleHeaderLen:], header)
	if err != nil {
		return nil, errBundleOpen
	}
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, fmt.Errorf("bundle payload: %w", err)
	}
	var b migrationBundle
	dec := json.NewDecoder(io.LimitReader(zr, maxBundleBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return nil, fmt.Errorf("bundle payload: %w", err)
	}
	if b.FormatVersion != bundleFormatVersion {
		return nil, fmt.Errorf("bundle payload format version %d is not supported", b.FormatVersion)
	}
	return &b, nil
}

// ImportOptions tune an import.
type ImportOptions struct {
	// AllowPlaintext lets an import with secret values proceed on a watcher
	// that has no secret.key, storing them unencrypted.
	AllowPlaintext bool
}

// ImportSummary is what an import reports; no secret values.
type ImportSummary struct {
	Account    string
	Targets    []string
	Secrets    int
	History    int
	Components int
}

// Import reads a bundle and writes it into this watcher's database, all or
// nothing. It talks to no daemon and builds nothing.
func (m *Migrator) Import(path, passphrase string, opts ImportOptions) (*ImportSummary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBundleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBundleBytes {
		return nil, errors.New("bundle is larger than this watcher will read")
	}
	b, err := openBundle(data, passphrase)
	if err != nil {
		return nil, err
	}
	return m.importBundle(b, opts)
}

func (m *Migrator) importBundle(b *migrationBundle, opts ImportOptions) (*ImportSummary, error) {
	if err := checkAccountSlug(b.Account); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	key := m.w.secretKey
	if key == "" && bundleHasSecrets(b) && !opts.AllowPlaintext {
		return nil, errors.New("this watcher has no secret key (QOOQ_WATCHER_SECRET_KEY), so the bundle's " +
			"credentials would be stored unencrypted; set the key first, or pass --allow-plaintext")
	}

	targets := make([]Target, 0, len(b.Targets))
	names := map[string]bool{}
	namespaces := map[string]string{}
	owners := map[string]string{}
	for i, bt := range b.Targets {
		t, err := targetFromColumns(bt.Columns)
		if err != nil {
			return nil, fmt.Errorf("bundle target %d: %w", i, err)
		}
		if t.Name == "" || names[t.Name] {
			return nil, fmt.Errorf("bundle target %d: missing or repeated name %q", i, t.Name)
		}
		// The bundle says which account it is for; every row in it has to
		// agree, or an edited bundle could land rows in someone else's space.
		if !inAccount(namespaceOf(&t), b.Account) {
			return nil, fmt.Errorf("bundle target %s is not in account %s", t.Name, b.Account)
		}
		if t.StackName != "" {
			return nil, fmt.Errorf("bundle target %s belongs to a stack", t.Name)
		}
		// Two targets on one component fight over it (checkComponentUnclaimed);
		// that check only sees rows already in the database, not each other.
		component := namespaceOf(&t) + "/" + t.ComponentName
		if other, dup := owners[component]; dup {
			return nil, fmt.Errorf("bundle targets %s and %s both deploy %s", other, t.Name, component)
		}
		owners[component] = t.Name
		names[t.Name] = true
		namespaces[t.Name] = namespaceOf(&t)
		if err := prepareImportedTarget(&t, bt.EncryptedInputs, key); err != nil {
			return nil, fmt.Errorf("target %s: %w", t.Name, err)
		}
		targets = append(targets, t)
	}
	// Encrypted here, before the transaction: each value costs a key
	// derivation (a fraction of a second), and inside the transaction that
	// time would be spent holding the database's write lock, which a running
	// watcher waits on for at most its busy timeout.
	secrets := make([]Secret, 0, len(b.Secrets))
	for _, s := range b.Secrets {
		if !inAccount(s.Namespace, b.Account) {
			return nil, fmt.Errorf("bundle secret %s/%s is not in account %s", s.Namespace, s.Name, b.Account)
		}
		enc, err := encryptCredential(s.Value, key)
		if err != nil {
			return nil, fmt.Errorf("secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		secrets = append(secrets, Secret{Namespace: s.Namespace, Name: s.Name, Value: enc})
	}
	for _, h := range b.History {
		if !names[h.TargetName] {
			return nil, fmt.Errorf("bundle history row for unknown target %q", h.TargetName)
		}
	}
	imported, err := importedComponentRows(b.Components, namespaces, key)
	if err != nil {
		return nil, err
	}

	err = m.w.db.Transaction(func(tx *gorm.DB) error {
		// Everything is checked before anything is written, and the writes
		// share this transaction: half an account on a node is worse than
		// none, because it looks like it worked.
		var clashes []string
		for _, t := range targets {
			var n int64
			if err := tx.Model(&Target{}).Where("name = ?", t.Name).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				clashes = append(clashes, "target "+t.Name)
				continue
			}
			if err := checkComponentUnclaimed(tx, &t); err != nil {
				clashes = append(clashes, err.Error())
			}
		}
		for _, s := range b.Secrets {
			var n int64
			if err := tx.Model(&Secret{}).Where("namespace = ? AND name = ?", s.Namespace, s.Name).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				clashes = append(clashes, "secret "+s.Namespace+"/"+s.Name)
			}
		}
		if len(clashes) > 0 {
			return fmt.Errorf("refusing to import, this node already has: %s", strings.Join(clashes, "; "))
		}

		for i := range targets {
			t := targets[i]
			if err := tx.Create(&t).Error; err != nil {
				return fmt.Errorf("insert target %s: %w", t.Name, err)
			}
			// Create leaves out zero values of columns with a default (an
			// upload target's empty branch would come back "main"); Save
			// writes every column as exported.
			if err := tx.Save(&t).Error; err != nil {
				return fmt.Errorf("insert target %s: %w", t.Name, err)
			}
		}
		for i := range secrets {
			if err := tx.Create(&secrets[i]).Error; err != nil {
				return fmt.Errorf("insert secret %s/%s: %w", secrets[i].Namespace, secrets[i].Name, err)
			}
		}
		for _, h := range b.History {
			h.ID = 0
			if err := tx.Create(&h).Error; err != nil {
				return fmt.Errorf("insert history of %s: %w", h.TargetName, err)
			}
		}
		for i := range imported {
			if err := tx.Create(&imported[i]).Error; err != nil {
				return fmt.Errorf("insert component spec: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sum := &ImportSummary{Account: b.Account, Secrets: len(b.Secrets), History: len(b.History), Components: len(imported)}
	for _, t := range targets {
		sum.Targets = append(sum.Targets, t.Name)
	}
	return sum, nil
}

// prepareImportedTarget re-encrypts a row's secrets under this node's key and
// resets what belongs to the source node or must not carry over.
func prepareImportedTarget(t *Target, encryptedInputs []string, key string) error {
	var err error
	if t.AuthCredential, err = encryptCredential(t.AuthCredential, key); err != nil {
		return err
	}
	if t.WebhookSecret, err = encryptCredential(t.WebhookSecret, key); err != nil {
		return err
	}
	if t.ServiceState, err = encryptCredential(t.ServiceState, key); err != nil {
		return err
	}
	if strings.TrimSpace(t.InputValues) != "" {
		var plain map[string]string
		if err := json.Unmarshal([]byte(t.InputValues), &plain); err != nil {
			return fmt.Errorf("input_values: %w", err)
		}
		enc := map[string]bool{}
		for _, n := range encryptedInputs {
			enc[n] = true
		}
		out := make(map[string]string, len(plain))
		for name, v := range plain {
			if enc[name] {
				if v, err = encryptCredential(v, key); err != nil {
					return fmt.Errorf("input %s: %w", name, err)
				}
			}
			out[name] = v
		}
		data, err := json.Marshal(out)
		if err != nil {
			return err
		}
		t.InputValues = string(data)
	}

	t.ID = 0
	// A lease names a watcher on the source node; here it would block this
	// node's own watcher until it expired.
	t.ClaimedBy = ""
	t.ClaimedUntil = nil
	// Nothing may deploy an imported target on its own: its components are
	// recreated by restore-imported, and the polling and holds are lifted by
	// whoever runs the migration once traffic has moved.
	t.ForceRebuild = false
	t.BuildTrigger = ""
	t.BuildActor = ""
	t.DeployPaused = true
	// A build in progress on the source node when it was exported never
	// finishes here: nothing on this node is running it. Left "building", the
	// row would describe an attempt that cannot end, and anything that waits
	// for builds to settle would wait forever.
	if t.LastBuildStatus == BuildStatusBuilding {
		t.LastBuildStatus = BuildStatusFailed
		t.LastBuildError = "a build was in progress on the source node when this target was exported; it did not finish there or here"
	}
	if t.QuotaHold == "" {
		t.QuotaHold = importHoldReason
	}
	t.RestoredAt = nil
	return nil
}

// importedComponentRows turns the bundle's components into pending rows,
// services before the app of each target, the spec encrypted at rest.
func importedComponentRows(comps []bundleComponent, targets map[string]string, key string) ([]ImportedComponent, error) {
	sorted := append([]bundleComponent(nil), comps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].Role == roleService && sorted[j].Role != roleService
	})
	seq := map[string]int{}
	var out []ImportedComponent
	for _, c := range sorted {
		ns, ok := targets[c.Target]
		if !ok {
			return nil, fmt.Errorf("bundle component %s/%s belongs to unknown target %q", c.Component.Namespace, c.Component.Name, c.Target)
		}
		// Restore creates exactly what is stored, so the namespace is checked
		// here: an edited bundle must not put a component into default or into
		// another account's space under cover of an account target.
		if c.Component.Namespace != ns {
			return nil, fmt.Errorf("bundle component %s/%s is not in its target %s's namespace %s",
				c.Component.Namespace, c.Component.Name, c.Target, ns)
		}
		if c.Role != roleService && c.Role != roleApp {
			return nil, fmt.Errorf("bundle component %s/%s has unknown role %q", c.Component.Namespace, c.Component.Name, c.Role)
		}
		if c.Component.Name == "" || c.Component.Image == "" {
			return nil, fmt.Errorf("bundle component of target %s has no name or image", c.Target)
		}
		spec, err := json.Marshal(c.Component)
		if err != nil {
			return nil, err
		}
		enc, err := encryptCredential(string(spec), key)
		if err != nil {
			return nil, err
		}
		out = append(out, ImportedComponent{
			TargetName: c.Target, Seq: seq[c.Target], Role: c.Role,
			Namespace: c.Component.Namespace, Name: c.Component.Name, Image: c.Component.Image,
			GroupName: c.GroupName, Spec: enc,
		})
		seq[c.Target]++
	}
	return out, nil
}

func bundleHasSecrets(b *migrationBundle) bool {
	if len(b.Secrets) > 0 || len(b.Components) > 0 {
		// Component env carries service passwords and input values.
		return true
	}
	for _, bt := range b.Targets {
		for _, col := range []string{"AuthCredential", "WebhookSecret", "ServiceState", "InputValues"} {
			var s string
			if raw, ok := bt.Columns[col]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
				return true
			}
		}
	}
	return false
}

// ReadPassphrase reads the bundle passphrase: from file when one is named,
// otherwise the first line of r. A trailing newline (and CR) is not part of
// it; anything else is.
func ReadPassphrase(r io.Reader, file string) (string, error) {
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read passphrase file: %w", err)
		}
		r = bytes.NewReader(data)
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read passphrase: %w", err)
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if err := checkPassphrase(line); err != nil {
		return "", err
	}
	return line, nil
}

// writeFileAtomic writes data to path with mode via a temporary file in the
// same directory and a rename, so a crash never leaves a truncated bundle
// under the name of a finished one.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
