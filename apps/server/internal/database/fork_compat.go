package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"fmt"
	"github.com/tilecast/tilecast/apps/server/internal/schemaorigin"
	"io/fs"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// ArchiveLineage describes the catalog used BEFORE COPY. The combined
// catalog has upstream numbering plus the strictly bounded TEST overlay.
// Historical SQL is never renamed on disk or assigned invented Goose rows.
type ArchiveLineage string

const (
	ArchiveFork     ArchiveLineage = "fork-135-138"
	ArchiveUpstream ArchiveLineage = "upstream"
	ArchiveJoined   ArchiveLineage = "teenkode-joined-v1"
)

//go:embed fork_history/*.sql
var forkHistory embed.FS

const forkGuardSHA = "cd7ba44e513696d84c62be23516bd72919a0c6209cc40b64a3c003f2a748b811"
const import154SHA = "3264e92e99ee5e40e145bef26de8ab07984cbc3d8885f6ea071f6749d73dabca"
const migrationLockKey int64 = 0x7463666f726b31

var complementSHA = map[int64]string{
	135: "9e129d4141b87eb69b6fd4b076ea006559ce87dc0641d43a572e02800172a234",
	136: "d2bae5bb04f2541190534c9e863c5c129059fe26d4439e9fd09a11aa6ba78e68",
	137: "fb4d2d356f3dca8c02b3dc6a2c2349a237cdbefaa800bdfd905e8643a422d806",
	138: "be81606ba3df90e575f5b8d5a3ae0633eb6688abaa8c7c1d170911b55161fe64",
}

func historySQL(content []byte, digest string, up bool) (string, error) {
	if fmt.Sprintf("%x", sha256.Sum256(content)) != digest {
		return "", fmt.Errorf("historical SQL does not match pinned sha256 %s", digest)
	}
	before, after, found := strings.Cut(string(content), "-- +goose Down")
	if !found || !strings.HasPrefix(before, "-- +goose Up") {
		return "", fmt.Errorf("unrecognized pinned migration framing")
	}
	if up {
		return before, nil
	}
	return after, nil
}

func migrationProviderFor(db *sql.DB, which ArchiveLineage, protectImports bool) (*goose.Provider, error) {
	catalog, e := Catalog()
	if e != nil {
		return nil, e
	}
	files := memoryFS{}
	opts := []goose.ProviderOption{goose.WithDisableGlobalRegistry(true)}
	for _, v := range catalog {
		if which == ArchiveFork && v.Version >= 135 {
			continue
		}
		if protectImports && v.Version == 154 {
			// Keep the released SQL file and its lock byte-for-byte. Goose wraps the
			// original SQL, our capture and the change log entry in one transaction.
			up, e := historySQL(v.Content, import154SHA, true)
			if e != nil {
				return nil, e
			}
			down, e := historySQL(v.Content, import154SHA, false)
			if e != nil {
				return nil, e
			}
			opts = append(opts, goose.WithGoMigrations(goose.NewGoMigration(154, &goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error { return importCountdown(ctx, tx, up) }}, &goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error { _, e := tx.ExecContext(ctx, down); return e }})))
			continue
		}
		files[v.File] = v.Content
	}
	if which == ArchiveFork {
		names, e := forkHistory.ReadDir("fork_history")
		if e != nil {
			return nil, e
		}
		for _, n := range names {
			b, e := forkHistory.ReadFile("fork_history/" + n.Name())
			if e != nil {
				return nil, e
			}
			files[n.Name()] = b
		}
	}
	fg, e := fs.Sub(files, migrationDir)
	if e != nil {
		return nil, e
	}
	lk, e := lock.NewPostgresSessionLocker()
	if e != nil {
		return nil, e
	}
	opts = append(opts, goose.WithSessionLocker(lk))
	return goose.NewProvider(goose.DialectPostgres, db, fg, opts...)
}

func importCountdown(ctx context.Context, tx *sql.Tx, originalUp string) error {
	// Existing API 3 instances (including a user-edited row, or even the same
	// ID owned by another plugin) must be left alone. Block simultaneous table
	// writers for this small migration, never infer an edit from timestamps.
	if _, e := tx.ExecContext(ctx, `LOCK TABLE public.countdown_bar_instances, public.plugin_instances IN SHARE ROW EXCLUSIVE MODE;
 CREATE TEMP TABLE tilecast_new_precise_countdowns ON COMMIT DROP AS
 SELECT b.id,to_char(b.target_time,'HH24:MI:SS') AS exact FROM public.countdown_bar_instances b
 WHERE b.schedule_type='weekly' AND extract(second FROM b.target_time)<>0
 AND NOT EXISTS(SELECT 1 FROM public.plugin_instances i WHERE i.id=b.id)`); e != nil {
		return e
	}
	if _, e := tx.ExecContext(ctx, originalUp); e != nil {
		return e
	}
	_, e := tx.ExecContext(ctx, `UPDATE public.plugin_instances i SET configuration=jsonb_set(i.configuration,'{targetTime}',to_jsonb(c.exact))
 FROM pg_temp.tilecast_new_precise_countdowns c WHERE i.id=c.id AND i.plugin_id='countdown_bar' AND i.kind='instance'
 AND i.configuration->>'scheduleType'='weekly' AND i.configuration->>'targetTime'=left(c.exact,5)`)
	return e
}

// withMigrationLock also spans the seam before and after Goose. This is
// separate from Goose's per-provider lock; dedicatedConn is never reused.
func withMigrationLock(ctx context.Context, db *sql.DB, run func() error) error {
	conn, e := db.Conn(ctx)
	if e != nil {
		return e
	}
	defer conn.Close()
	if _, e = conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockKey); e != nil {
		return e
	}
	// db is opened for the migration call and is closed by the caller, so an
	// interrupted connection (including failed unlock) cannot leak to app pool.
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationLockKey)
	}()
	return run()
}

type liveState struct {
	v                                    int64
	test, fonts, classes, mosaic, marked bool
	origin                               string
	at                                   int64
}

func inspectLive(ctx context.Context, tx *sql.Tx) (liveState, error) {
	var s liveState
	var ledger, app bool
	e := tx.QueryRowContext(ctx, `SELECT to_regclass('public.goose_db_version') IS NOT NULL,to_regclass('public.organization_settings') IS NOT NULL,to_regclass('public.tilecast_fork_compat_v1') IS NOT NULL`).Scan(&ledger, &app, &s.marked)
	if e != nil {
		return s, e
	}
	if !ledger {
		var other bool
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class WHERE relnamespace=to_regnamespace('public')) OR EXISTS(SELECT 1 FROM pg_proc WHERE pronamespace=to_regnamespace('public')) OR EXISTS(SELECT 1 FROM pg_type WHERE typnamespace=to_regnamespace('public'))`).Scan(&other); e != nil {
			return s, e
		}
		if app || s.marked || other {
			return s, fmt.Errorf("Tilecast objects exist without their migration ledger")
		}
		return s, nil
	}
	cat, e := Catalog()
	if e != nil {
		return s, e
	}
	rows, e := tx.QueryContext(ctx, `SELECT version_id,is_applied FROM public.goose_db_version ORDER BY id`)
	if e != nil {
		return s, e
	}
	i := 0
	for rows.Next() {
		var v int64
		var enabled bool
		if e = rows.Scan(&v, &enabled); e != nil {
			rows.Close()
			return s, e
		}
		if !enabled || i == 0 && v != 0 || i > 0 && (i-1 >= len(cat) || v != cat[i-1].Version) {
			rows.Close()
			return s, fmt.Errorf("unknown or incomplete Goose history at entry %d (v%d)", i, v)
		}
		i++
		s.v = v
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return s, e
	}
	if i == 0 {
		return s, fmt.Errorf("empty migration ledger")
	}
	var definition string
	e = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=to_regclass('public.player_releases') AND conname='player_releases_family_shape_check'),''),
 to_regclass('public.widget_font_references') IS NOT NULL,
 EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('public.takeovers') AND attname='class' AND NOT attisdropped),
 to_regclass('public.mosaic_state') IS NOT NULL`).Scan(&definition, &s.fonts, &s.classes, &s.mosaic)
	if e != nil {
		return s, e
	}
	s.test = strings.Contains(definition, "org.tilecast.player.test")
	if s.v >= 134 {
		if e := verifyPinnedConstraint(definition, s.test); e != nil {
			return s, e
		}
	}
	if s.marked {
		e = tx.QueryRowContext(ctx, `SELECT origin,adopted_at FROM public.tilecast_fork_compat_v1 WHERE singleton`).Scan(&s.origin, &s.at)
		if e != nil {
			return s, e
		}
		if s.at > s.v || s.origin != "upstream" && s.origin != "fork" || s.origin == "fork" && (s.at < 135 || s.at > 138) || s.origin == "upstream" && s.at < 138 || !s.test {
			return s, fmt.Errorf("invalid saved migration provenance at v%d", s.v)
		}
	}
	legacy := !s.marked && s.test
	if legacy && (s.v < 135 || s.v > 138) {
		return s, fmt.Errorf("unknown unmarked TEST schema at v%d", s.v)
	}
	var wantFonts, wantClasses, wantMosaic bool
	if legacy {
		wantFonts = s.v >= 136
		wantClasses = s.v >= 137
	} else {
		wantFonts = s.v >= 135
		wantClasses = s.v >= 136
		wantMosaic = s.v >= 138
	}
	if s.v >= 0 {
		rows, e := tx.QueryContext(ctx, "SELECT tablename FROM pg_tables WHERE schemaname='public' AND tablename NOT IN ('goose_db_version','tilecast_fork_compat_v1') ORDER BY tablename")
		if e != nil {
			return s, e
		}
		var names []string
		for rows.Next() {
			var n string
			if e = rows.Scan(&n); e != nil {
				rows.Close()
				return s, e
			}
			names = append(names, n)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return s, e
		}
		side := ArchiveUpstream
		if legacy {
			side = ArchiveFork
		}
		var columnData string
		if e := tx.QueryRowContext(ctx, schemaorigin.PhysicalColumns).Scan(&columnData); e != nil {
			return s, e
		}
		if s.v == 0 {
			if len(names) > 0 {
				return s, fmt.Errorf("nonempty application schema with only Goose version zero")
			}
			return s, nil
		}
		pin := pinFor(s.v, side)
		if !schemaTablesMatch(s.v, side, names) || schemaorigin.Hash(columnData) != pin.Columns || !s.marked && schemaorigin.Hash(definition) != pin.Guard {
			return s, fmt.Errorf("catalog tables do not match %s v%d; refused before migration", side, s.v)
		}
	}
	if s.fonts != wantFonts || s.classes != wantClasses || s.mosaic != wantMosaic {
		return s, fmt.Errorf("schema fingerprints disagree with Goose v%d (TEST=%v/fonts=%v/class=%v/Mosaic=%v); no changes made", s.v, s.test, s.fonts, s.classes, s.mosaic)
	}
	return s, nil
}

func marker(ctx context.Context, tx *sql.Tx, origin string, at int64) error {
	if _, e := tx.ExecContext(ctx, `CREATE TABLE public.tilecast_fork_compat_v1(singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),origin text NOT NULL CHECK(origin IN ('fork','upstream')),adopted_at int8 NOT NULL CHECK(adopted_at>=135))`); e != nil {
		return e
	}
	_, e := tx.ExecContext(ctx, `INSERT INTO public.tilecast_fork_compat_v1(origin,adopted_at) VALUES($1,$2)`, origin, at)
	return e
}

func prepareFork(ctx context.Context, db *sql.DB) error {
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	s, e := inspectLive(ctx, tx)
	if e != nil {
		return e
	}
	if s.marked || !s.test {
		return nil
	}
	if s.v <= 136 {
		if _, e = tx.ExecContext(ctx, `UPDATE public.widgets SET configuration=jsonb_set(configuration,'{urlTemplatesEnabled}','true')
  WHERE provider='website' AND NOT configuration ? 'urlTemplatesEnabled'
  AND substring(configuration->>'url' FROM '^[^?#]*[?]([^#]*)') ~ '(^|&)[^&{}=#]+=[^&]*[{](screen[.]id|date|time|datetime|data[.][A-Za-z_][A-Za-z0-9_-]*(:[0-9]{1,3})?)[}]'`); e != nil {
			return e
		}
	}
	cat, e := Catalog()
	if e != nil {
		return e
	}
	for _, v := range cat {
		if v.Version == s.v {
			body, e := historySQL(v.Content, complementSHA[s.v], true)
			if e != nil {
				return e
			}
			if _, e = tx.ExecContext(ctx, body); e != nil {
				return fmt.Errorf("apply missing %s: %w", v.File, e)
			}
			if e = marker(ctx, tx, "fork", s.v); e != nil {
				return e
			}
			return tx.Commit()
		}
	}
	return fmt.Errorf("missing corresponding upstream migration for fork v%d", s.v)
}

func addForkGuard(ctx context.Context, db *sql.DB) error {
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	s, e := inspectLive(ctx, tx)
	if e != nil {
		return e
	}
	if s.marked {
		return nil
	}
	if s.test || s.v < 138 {
		return fmt.Errorf("cannot apply fork overlay to unrecognized schema at v%d", s.v)
	}
	b, e := forkHistory.ReadFile("fork_history/00135_fork_test_android_releases.sql")
	if e != nil {
		return e
	}
	up, e := historySQL(b, forkGuardSHA, true)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, up); e != nil {
		return fmt.Errorf("install bounded TEST release constraint: %w", e)
	}
	if e = marker(ctx, tx, "upstream", s.v); e != nil {
		return e
	}
	return tx.Commit()
}

func MigrateToLineage(ctx context.Context, databaseURL string, v int64, which ArchiveLineage) error {
	if err := validateCatalogPins(); err != nil {
		return err
	}
	if which != ArchiveFork && which != ArchiveUpstream && which != ArchiveJoined {
		return fmt.Errorf("unknown archived migration lineage %q", which)
	}
	if which == ArchiveFork && (v < 135 || v > 138) || which == ArchiveJoined && v < 138 {
		return fmt.Errorf("archive v%d does not match lineage %s", v, which)
	}
	db, e := sql.Open("pgx", databaseURL)
	if e != nil {
		return e
	}
	defer db.Close()
	return withMigrationLock(ctx, db, func() error {
		p, e := migrationProviderFor(db, which, false)
		if e != nil {
			return e
		}
		if _, e = p.UpTo(ctx, v); e != nil {
			return e
		}
		if which == ArchiveJoined {
			return addForkGuard(ctx, db)
		}
		return nil
	})
}
