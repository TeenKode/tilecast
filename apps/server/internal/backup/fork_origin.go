package backup

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tilecast/tilecast/apps/server/internal/database"
	"github.com/tilecast/tilecast/apps/server/internal/schemaorigin"
)

// Generated on PostgreSQL 17 from TeenKode/tilecast@a25fd505 using its
// actual MigrationTo, and cross-checked against gbyo/tilecast@43c3e2e4.
var legacyForkShape = map[int64]struct{ tables, columns string }{
	135: {"e7b968c9f2432bec59e13d039585802ab23b0a5b464e1a78bbe69732ce34dca9", "8f72ab939354f8b765202223d6fb962b68850cd7825a96283c04e8bd354b1ae0"},
	136: {"340f3120dda59c2679f0813f61ba9fb0df6f81064558bc5d3b80e983d0ac3864", "ef5859fffd9f98096f4c9f0471ea84effc23777a737f457eb655f5ef1bfc66f8"},
	137: {"340f3120dda59c2679f0813f61ba9fb0df6f81064558bc5d3b80e983d0ac3864", "7838c38b4da84c0249dca4e61c21bb98f63f1ea6b52d42bc4e2b5a76675cc4e2"},
	138: {"340f3120dda59c2679f0813f61ba9fb0df6f81064558bc5d3b80e983d0ac3864", "7838c38b4da84c0249dca4e61c21bb98f63f1ea6b52d42bc4e2b5a76675cc4e2"},
}

// Unrecognized or customized layouts can still be backed up. Do not
// attach a fork stamp to them or to a stock schema with the same number.
func snapshotForkOrigin(ctx context.Context, tx pgx.Tx, version int64, names []string) (string, string, error) {
	expect, ok := legacyForkShape[version]
	if !ok || schemaorigin.Tables(names) != expect.tables {
		return "", "", nil
	}
	catalog, err := database.Catalog()
	if err != nil {
		return "", "", err
	}
	expected := []int64{0}
	for _, entry := range catalog {
		if entry.Version > version {
			break
		}
		expected = append(expected, entry.Version)
	}
	var ledger []int64
	var applied bool
	if err = tx.QueryRow(ctx, "SELECT array_agg(version_id ORDER BY id),bool_and(is_applied) FROM public.goose_db_version").Scan(&ledger, &applied); err != nil {
		return "", "", err
	}
	if !applied || !slices.Equal(expected, ledger) {
		return "", "", nil
	}
	var guard, cols string
	if err := tx.QueryRow(ctx, schemaorigin.ReleaseGuard).Scan(&guard); err != nil {
		return "", "", err
	}
	if schemaorigin.Hash(guard) != schemaorigin.ForkGuard {
		return "", "", nil
	}
	if err := tx.QueryRow(ctx, schemaorigin.PhysicalColumns).Scan(&cols); err != nil {
		return "", "", err
	}
	if schemaorigin.Hash(cols) != expect.columns {
		return "", "", nil
	}
	return schemaorigin.Fork, schemaorigin.Proof(schemaorigin.Fork, version, expect.tables, expect.columns, schemaorigin.ForkGuard), nil
}

func checkForkArchiveMetadata(m Manifest) error {
	if m.SchemaLineage == "" && m.SchemaProof == "" {
		for _, t := range m.Database.Tables {
			if m.SchemaVersion == 138 && t.Name == "mosaic_state" || m.SchemaVersion == 135 && t.Name == "widget_font_references" {
				return fmt.Errorf("archive v%d contains upstream-only %s: restore with its original release or a verified joined build", m.SchemaVersion, t.Name)
			}
		}
		return nil
	} // original unlabelled archives keep their old behavior here
	shape, ok := legacyForkShape[m.SchemaVersion]
	if !ok || m.SchemaLineage != schemaorigin.Fork {
		return fmt.Errorf("archive schema lineage %q is not supported by this fork", m.SchemaLineage)
	}
	names := make([]string, 0, len(m.Database.Tables))
	for _, t := range m.Database.Tables {
		names = append(names, t.Name)
	}
	if schemaorigin.Tables(names) != shape.tables || m.SchemaProof != schemaorigin.Proof(schemaorigin.Fork, m.SchemaVersion, shape.tables, shape.columns, schemaorigin.ForkGuard) {
		return fmt.Errorf("archive schema lineage fingerprint does not match fork v%d", m.SchemaVersion)
	}
	return nil
}
