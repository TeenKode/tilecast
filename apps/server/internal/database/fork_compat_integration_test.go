package database

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/tilecast/tilecast/apps/server/internal/testdb"
)

func compatDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	u := testdb.New(t)
	db, e := sql.Open("pgx", u)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	return u, db
}
func mustExecCompat(t *testing.T, db *sql.DB, s string) {
	t.Helper()
	if _, e := db.ExecContext(t.Context(), s); e != nil {
		t.Fatal(e)
	}
}
func snapshotString(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	var value string
	if e := db.QueryRowContext(t.Context(), query).Scan(&value); e != nil {
		t.Fatal(e)
	}
	return value
}

const compactLedger = `SELECT string_agg(id::text || ':' || version_id::text || ':' || is_applied::text,',' ORDER BY id) FROM public.goose_db_version`

func TestLineageRefusesMixedWithoutMutation(t *testing.T) {
	for _, tc := range []struct{ name, corruption string }{
		{"missing_ledger_entry", "DELETE FROM goose_db_version WHERE version_id=100"},
		{"swap_visible_columns", "ALTER TABLE takeovers RENAME COLUMN name TO tmp_fixture_name;ALTER TABLE takeovers RENAME COLUMN status TO name;ALTER TABLE takeovers RENAME COLUMN tmp_fixture_name TO status"},
		{"change_column_type", "ALTER TABLE takeovers ALTER COLUMN name TYPE varchar(180)"},
		{"wrong_physical_column", "ALTER TABLE takeovers ADD COLUMN extra int"},
		{"fabricated_mosaic", "CREATE TABLE mosaic_state(singleton bool)"},
		{"relaxed_test_guard", "ALTER TABLE player_releases DROP CONSTRAINT player_releases_family_shape_check;ALTER TABLE player_releases ADD CONSTRAINT player_releases_family_shape_check CHECK (application_id='org.tilecast.player.test' OR true)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, d := compatDB(t)
			if e := MigrateToLineage(t.Context(), u, 138, ArchiveFork); e != nil {
				t.Fatal(e)
			}
			mustExecCompat(t, d, "INSERT INTO organization_settings(organization_name) VALUES('Preserve sentinel')")
			mustExecCompat(t, d, tc.corruption)
			before := snapshotString(t, d, compactLedger)
			if e := Migrate(t.Context(), u); e == nil {
				t.Fatal("accepted unsupported history")
			}
			if after := snapshotString(t, d, compactLedger); after != before {
				t.Fatal("rejected history was modified")
			}
			if got := snapshotString(t, d, "SELECT organization_name||':'||(to_regclass('public.tilecast_fork_compat_v1') IS NULL)::text FROM organization_settings"); got != "Preserve sentinel:true" {
				t.Fatal(got)
			}
		})
	}
	t.Run("nonempty_schema_without_ledger", func(t *testing.T) {
		u, d := compatDB(t)
		mustExecCompat(t, d, "CREATE TABLE takeovers(keep int);INSERT INTO takeovers VALUES(37)")
		if e := Migrate(t.Context(), u); e == nil {
			t.Fatal("partially initialized DB accepted")
		}
		if got := snapshotString(t, d, "SELECT keep::text||':'||(to_regclass('public.goose_db_version') IS NULL)::text FROM takeovers"); got != "37:true" {
			t.Fatal(got)
		}
	})
}

func TestHistoricalCounterpartIsAtomicAndNotReplayed(t *testing.T) {
	for _, v := range []int64{135, 136, 137, 138} {
		t.Run(fmt.Sprint(v), func(t *testing.T) {
			u, d := compatDB(t)
			ctx := t.Context()
			if e := MigrateToLineage(ctx, u, v, ArchiveFork); e != nil {
				t.Fatal(e)
			}
			before := snapshotString(t, d, compactLedger)
			if e := withMigrationLock(ctx, d, func() error { return prepareFork(ctx, d) }); e != nil {
				t.Fatal(e)
			}
			if after := snapshotString(t, d, compactLedger); before != after {
				t.Fatal("adoption rewrote Goose history")
			}
			mustExecCompat(t, d, "INSERT INTO organization_settings(organization_name) VALUES('Resume')")
			if v == 138 {
				mustExecCompat(t, d, "UPDATE mosaic_state SET consent='declined',revision=7")
			}
			var wg sync.WaitGroup
			errs := make(chan error, 2)
			for range 2 {
				wg.Add(1)
				go func() { defer wg.Done(); errs <- Migrate(ctx, u) }()
			}
			wg.Wait()
			close(errs)
			for e := range errs {
				if e != nil {
					t.Fatal(e)
				}
			}
			if v == 138 {
				if got := snapshotString(t, d, "SELECT consent||':'||revision FROM mosaic_state"); got != "declined:7" {
					t.Fatalf("replayed/reset Mosaic: %s", got)
				}
			}
			if after := snapshotString(t, d, compactLedger); !strings.HasPrefix(after, before+",") {
				t.Fatal("preexisting history changed")
			}
			if got := snapshotString(t, d, "SELECT origin||':'||adopted_at FROM tilecast_fork_compat_v1"); got != fmt.Sprintf("fork:%d", v) {
				t.Fatalf("bad marker %s", got)
			}
		})
	}
}
func TestCountdownMigrationOnlyAdjustsNewRows(t *testing.T) {
	u, d := compatDB(t)
	if e := MigrateTo(t.Context(), u, 151); e != nil {
		t.Fatal(e)
	}
	mustExecCompat(t, d, `INSERT INTO organization_settings(organization_name) VALUES('Fixture');
 INSERT INTO users(id,name,username,password_hash,role) VALUES('00000000-0000-4000-8000-000000000011','Fixture','fixture-owner','none','owner');
 INSERT INTO countdown_bar_instances(id,organization_id,name,message,schedule_type,target_time,days_of_week,timezone,lead_time_seconds,display_mode,height_px,target_scope,created_by)
 SELECT k::uuid,o.id,n,'Starts','weekly',tm::time,ARRAY[1,3]::smallint[],'UTC',120,'overlay',72,'all','00000000-0000-4000-8000-000000000011'
 FROM organization_settings o CROSS JOIN (VALUES('00000000-0000-4000-8000-000000000021','New','10:00:37'),('00000000-0000-4000-8000-000000000022','Edited','10:00:37'),('00000000-0000-4000-8000-000000000023','Minute','10:00:00')) AS b(k,n,tm);
 INSERT INTO plugin_instances(id,organization_id,plugin_id,kind,name,configuration)
 SELECT '00000000-0000-4000-8000-000000000022',id,'countdown_bar','instance','Edited','{"targetTime":"09:12","edited":true}' FROM organization_settings`)
	for range 2 {
		if e := Migrate(t.Context(), u); e != nil {
			t.Fatal(e)
		}
	}
	if got := snapshotString(t, d, `SELECT string_agg(name||'='||(configuration->>'targetTime')||':'||coalesce(configuration->>'edited','-'),',' ORDER BY name) FROM plugin_instances WHERE plugin_id='countdown_bar'`); got != "Edited=09:12:true,Minute=10:00:-,New=10:00:37:-" {
		t.Fatal(got)
	}
}
func TestPinnedSchemasCoverWholeCatalog(t *testing.T) {
	if e := validateCatalogPins(); e != nil {
		t.Fatal(e)
	}
}
