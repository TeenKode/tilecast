package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tilecast/tilecast/apps/server/internal/database"
	"github.com/tilecast/tilecast/apps/server/internal/schemaorigin"
	"github.com/tilecast/tilecast/apps/server/internal/testdb"
)

func TestPortableArchivesIdentifyRealForkHistory(t *testing.T) {
	for _, v := range []int64{135, 136, 137, 138} {
		t.Run(fmt.Sprint(v), func(t *testing.T) {
			ctx := t.Context()
			url := testdb.New(t)
			if e := database.MigrateTo(ctx, url, v); e != nil {
				t.Fatal(e)
			}
			db, e := database.Open(ctx, url)
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			if _, e = db.Exec(ctx, "INSERT INTO organization_settings(organization_name) VALUES('Archive fixture')"); e != nil {
				t.Fatal(e)
			}
			tmp := t.TempDir()
			opts := CreateOptions{DB: db, MediaRoot: filepath.Join(tmp, "media"), UpdatesRoot: filepath.Join(tmp, "updates"), BackupRoot: filepath.Join(tmp, "backups"), Kind: KindManual}
			archive, e := Create(ctx, opts)
			if e != nil {
				t.Fatal(e)
			}
			checked, e := Verify(ctx, archive.Path, Limits{})
			if e != nil {
				t.Fatal(e)
			}
			m := checked.Manifest
			if m.SchemaVersion != v || m.SchemaLineage != schemaorigin.Fork || len(m.SchemaProof) != 64 {
				t.Fatalf("missing verified catalog stamp for v%d: %q, %q", m.SchemaVersion, m.SchemaLineage, m.SchemaProof)
			}
			if _, e = Plan(ctx, db, archive.Path, Limits{}); e != nil {
				t.Fatal(e)
			}
			m.SchemaProof = "incorrect"
			if e = checkForkArchiveMetadata(m); e == nil {
				t.Fatal("bad supplied stamp accepted")
			}
			restoredURL := testdb.New(t)
			if e = database.Migrate(ctx, restoredURL); e != nil {
				t.Fatal(e)
			}
			dest, e := database.Open(ctx, restoredURL)
			if e != nil {
				t.Fatal(e)
			}
			defer dest.Close()
			if _, e = dest.Exec(ctx, "INSERT INTO organization_settings(organization_name) VALUES('Pre-restore sentinel')"); e != nil {
				t.Fatal(e)
			}
			oldDir := t.TempDir()
			target := ApplyOptions{DB: dest, DatabaseURL: restoredURL, ArchivePath: archive.Path, MediaRoot: filepath.Join(oldDir, "media"), UpdatesRoot: filepath.Join(oldDir, "updates"), BackupRoot: filepath.Join(oldDir, "backups"), ConfirmIdentityMismatch: true}
			for _, dir := range []string{target.MediaRoot, target.UpdatesRoot, target.BackupRoot} {
				if e = os.MkdirAll(dir, 0700); e != nil {
					t.Fatal(e)
				}
			}
			recovered, e := Apply(ctx, target)
			if e != nil {
				t.Fatal(e)
			}
			if recovered.PreRestoreBackup == "" {
				t.Fatal("expected a real pre-restore backup")
			}
			if _, e = Verify(ctx, filepath.Join(target.BackupRoot, recovered.PreRestoreBackup), Limits{}); e != nil {
				t.Fatal(e)
			}
			var org string
			if e = dest.QueryRow(ctx, "SELECT organization_name FROM organization_settings").Scan(&org); e != nil || org != "Archive fixture" {
				t.Fatalf("restored organization=%q error=%v", org, e)
			}
			if v == 137 {
				if _, e = db.Exec(ctx, "DELETE FROM public.goose_db_version WHERE version_id=100"); e != nil {
					t.Fatal(e)
				}
				bad, e := Create(ctx, opts)
				if e != nil {
					t.Fatal(e)
				}
				if bad.Manifest.SchemaLineage != "" || bad.Manifest.SchemaProof != "" {
					t.Fatal("malformed ledger was stamped as a recognized fork")
				}
			}

			if v != 138 {
				return
			}
			// A syntactically valid archive may still contain rows that violate the
			// release schema. A failure AFTER the new schema was cleared and COPY
			// started must leave the existing target and its seed values intact.
			if _, e = dest.Exec(ctx, "UPDATE organization_settings SET organization_name='Rollback sentinel';UPDATE activity_retention_settings SET raw_event_days=74"); e != nil {
				t.Fatal(e)
			}
			if _, e = db.Exec(ctx, "ALTER TABLE activity_retention_settings DROP CONSTRAINT activity_retention_settings_raw_event_days_check;UPDATE activity_retention_settings SET raw_event_days=9999"); e != nil {
				t.Fatal(e)
			}
			invalid, e := Create(ctx, opts)
			if e != nil {
				t.Fatal(e)
			}
			target.ArchivePath = invalid.Path
			_, e = Apply(ctx, target)
			if e == nil || !strings.Contains(e.Error(), "activity_retention_settings_raw_event_days_check") {
				t.Fatalf("expected staged COPY guard rejection: %v", e)
			}
			var preserved bool
			if e = dest.QueryRow(ctx, "SELECT (SELECT organization_name FROM organization_settings)='Rollback sentinel' AND (SELECT raw_event_days FROM activity_retention_settings)=74 AND to_regnamespace('tilecast_prerestore') IS NULL").Scan(&preserved); e != nil || !preserved {
				t.Fatalf("original schema was not restored: %v, %v", preserved, e)
			}
			// Extra fields change positional COPY. A still-recoverable custom DB
			// must remain backuppable, but must not be labelled as the exact release.
			if _, e = db.Exec(ctx, "ALTER TABLE takeovers ADD COLUMN local_extension text"); e != nil {
				t.Fatal(e)
			}
			modified, e := Create(ctx, opts)
			if e != nil {
				t.Fatal(e)
			}
			if modified.Manifest.SchemaLineage != "" || modified.Manifest.SchemaProof != "" {
				t.Fatal("custom layout was misidentified")
			}
		})
	}
}
func TestConflictingOriginalBackupRejectedAtPlanning(t *testing.T) {
	for _, m := range []Manifest{
		{SchemaVersion: 138, Database: DatabaseManifest{Tables: []TableDump{{Name: "mosaic_state"}}}},
		{SchemaVersion: 135, Database: DatabaseManifest{Tables: []TableDump{{Name: "widget_font_references"}}}},
		{SchemaVersion: 138, SchemaLineage: schemaorigin.Joined},
	} {
		if checkForkArchiveMetadata(m) == nil {
			t.Fatal("known incompatible archive accepted")
		}
	}
	for _, v := range []int64{135, 136, 137, 138} {
		if e := checkForkArchiveMetadata(Manifest{SchemaVersion: v}); e != nil {
			t.Fatalf("lost unlabelled historical behavior: %v", e)
		}
	}
}
