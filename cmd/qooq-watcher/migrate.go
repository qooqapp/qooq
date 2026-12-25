package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/viper"
	"github.com/weedbox/common-modules/configs"
	"github.com/weedbox/common-modules/database"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/qooqapp/qooq/internal/watcher"
)

const migrateUsage = `usage:
  qooq-watcher migrate images --account <slug>
  qooq-watcher migrate export --account <slug> --out <file> [--passphrase-file <path>]
  qooq-watcher migrate import [--passphrase-file <path>] [--allow-plaintext] <file>

The passphrase is read from --passphrase-file, or else from the first line of
standard input; at least 16 characters. Configuration (database, secret key,
qooqd address) is the watcher's own: QOOQ_WATCHER_* and config.yaml.
`

// runMigrate runs one migrate subcommand and returns the exit code.
//
// It opens the database through the same connector module the service uses
// (db_module.go), in a graph with nothing else in it: no HTTP server, no
// daemon, no watcher module — so no sweep, no instance id and no lock, and
// nothing that could act on the rows while they are being read or written.
func runMigrate(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprint(stderr, migrateUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("migrate "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	account := fs.String("account", "", "account slug")
	out := fs.String("out", "", "bundle file to write")
	passFile := fs.String("passphrase-file", "", "read the passphrase from this file instead of stdin")
	allowPlain := fs.Bool("allow-plaintext", false, "import even though this watcher has no secret key")
	if err := fs.Parse(rest); err != nil {
		return 2
	}

	var err error
	switch sub {
	case "images":
		err = withMigrator(stderr, func(ctx context.Context, m *watcher.Migrator) error {
			refs, err := m.Images(ctx, *account)
			if err != nil {
				return err
			}
			for _, r := range refs {
				_, _ = fmt.Fprintln(stdout, r)
			}
			return nil
		})
	case "export":
		if *out == "" {
			err = errors.New("--out is required")
			break
		}
		var pass string
		if pass, err = watcher.ReadPassphrase(stdin, *passFile); err != nil {
			break
		}
		err = withMigrator(stderr, func(ctx context.Context, m *watcher.Migrator) error {
			sum, err := m.Export(ctx, *account, pass, *out)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(stderr, "exported account %s to %s: %d targets, %d secrets, %d history rows, %d components\n",
				*account, *out, sum.Targets, sum.Secrets, sum.History, sum.Components)
			for _, img := range sum.Images {
				_, _ = fmt.Fprintf(stderr, "  image %s\n", img)
			}
			for _, s := range sum.Skipped {
				_, _ = fmt.Fprintf(stderr, "  skipped %s (no target owns it)\n", s)
			}
			return nil
		})
	case "import":
		if fs.NArg() != 1 {
			err = errors.New("import takes exactly one bundle file")
			break
		}
		var pass string
		if pass, err = watcher.ReadPassphrase(stdin, *passFile); err != nil {
			break
		}
		err = withMigrator(stderr, func(ctx context.Context, m *watcher.Migrator) error {
			sum, err := m.Import(fs.Arg(0), pass, watcher.ImportOptions{AllowPlaintext: *allowPlain})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(stderr, "imported account %s: targets %s, %d secrets, %d history rows, %d components waiting for restore-imported\n",
				sum.Account, strings.Join(sum.Targets, ", "), sum.Secrets, sum.History, sum.Components)
			_, _ = fmt.Fprintln(stderr, "every imported target is paused and held; nothing deploys until the hold is lifted")
			return nil
		})
	default:
		_, _ = fmt.Fprint(stderr, migrateUsage)
		return 2
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "qooq-watcher migrate:", err)
		return 1
	}
	return 0
}

// withMigrator opens the configured database, runs fn, and closes it.
func withMigrator(stderr io.Writer, fn func(context.Context, *watcher.Migrator) error) error {
	// NewConfig prints "no configuration file was loaded" on stdout, which
	// `migrate images` reserves for image refs a script reads. Same config,
	// the notice goes to stderr.
	stdout := os.Stdout
	os.Stdout = os.Stderr
	config := configs.NewConfig("QOOQ_WATCHER")
	os.Stdout = stdout
	dbModule, dbScope, err := databaseModule(dbDriver())
	if err != nil {
		return err
	}
	// Warnings and errors only, and to stderr: `migrate images` prints refs on
	// stdout for a script to read, and connector chatter there would be read
	// as image names.
	log := zap.New(zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()),
		zapcore.AddSync(stderr), zapcore.WarnLevel))

	var conn database.DatabaseConnector
	app := fx.New(
		fx.NopLogger,
		fx.Supply(config),
		fx.Supply(log),
		dbModule,
		fx.Invoke(func(c database.DatabaseConnector) { conn = c }),
	)
	if err := app.Err(); err != nil {
		return err
	}
	applyDBDefaults(dbScope)
	// The connector creates a missing file. For the service that is a first
	// start; here it would be a typo in the path, and an import into a fresh
	// file nobody serves looks exactly like a successful one.
	if dbScope == "sqlite" {
		path := viper.GetString("sqlite.path")
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("no watcher database at %s (QOOQ_WATCHER_SQLITE_PATH): %w", path, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if err := app.Start(ctx); err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		_ = app.Stop(stopCtx)
	}()

	m, err := watcher.NewMigrator(watcher.MigrateConfigFromViper(conn.GetDB(), stderr))
	if err != nil {
		return err
	}
	return fn(ctx, m)
}
