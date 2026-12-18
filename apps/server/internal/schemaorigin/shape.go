// Package schemaorigin identifies historical PostgreSQL catalogs without
// assigning a migration ID. Its fingerprints are structural, not signatures.
package schemaorigin

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const Fork = "fork-135-138"
const Joined = "teenkode-joined-v1"

// PhysicalColumns enumerates the fields positional COPY can see. Ignore the
// two migration ledgers, whose rows are deliberately not archived.
const PhysicalColumns = `SELECT COALESCE(string_agg(concat_ws('|',c.relname,a.attname,format_type(a.atttypid,a.atttypmod),a.attnotnull,a.attidentity,a.attgenerated),E'\n' ORDER BY c.relname COLLATE "C",a.attnum),'')
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_attribute a ON a.attrelid=c.oid
 WHERE n.nspname='public' AND c.relkind IN ('r','p') AND c.relname NOT IN ('goose_db_version','tilecast_fork_compat_v1') AND a.attnum>0 AND NOT a.attisdropped`

const ReleaseGuard = `SELECT COALESCE((SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=to_regclass('public.player_releases') AND conname='player_releases_family_shape_check'),'')`
const ForkGuard = "60c964fc7f03f8d5ebbe6fd87bd92068ef37f4895e9da73ddb083c896b8323bd"

func Hash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func Tables(names []string) string {
	n := slices.Clone(names)
	sort.Strings(n)
	return Hash(strings.Join(n, "\n"))
}
func Proof(catalog string, version int64, tables, columns, guardHash string) string {
	return Hash(fmt.Sprintf("tilecast-archive-origin-v1-visible-column-order\n%s\n%d\n%s\n%s\n%s", catalog, version, tables, columns, guardHash))
}
