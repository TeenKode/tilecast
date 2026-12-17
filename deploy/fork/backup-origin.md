# Historical database origins in portable backups

This change does not synchronize upstream, run a migration, alter a deployment,
or change the fork's signed APK or image. It adds optional provenance fields
to the stock portable-backup manifest before a future upstream integration.
Existing releases ignore unknown manifest fields. A native pg_dump retains
its original schema, constraints, and Goose ledger and does not use these fields.

The fork and upstream use different SQL for Goose versions 135–138. For
those versions only, the fork stamps new portable archives inside their
existing repeatable-read transaction once all four facts match: the complete
ordered applied ledger, sorted public table names, the positional column
definitions (the visible COPY order, not gaps left by dropped columns), and the original bounded Android TEST release CHECK. The
structural SHA-256 stamp is not a signature and does not authenticate an
untrusted archive. The verified reference is TeenKode/tilecast at
a25fd5051847243728f172f2c63b5849edfd3617 on PostgreSQL 17, the major used by
the project's Docker deployment.

A database with additional columns/tables can still be backed up. It is not
mislabeled as a standard release. The existing fork rejects contradictory
supplied stamps and clearly upstream-only layouts before staging or replacing
a database. Old unlabelled fork archives keep their original behavior on the
old fork binary. To restore a genuinely ambiguous unlabelled 136/137 archive
under a future combined build, first use its independently verified original
binary on an isolated replacement, then produce a stamped backup or dump.
No real installation or signing key is required by the regression tests.

When a real archive is applied, the untouched original schema stays renamed
until validation succeeds. The replacement schema now clears its own seeded
singletons before COPY; without this, versions 135–138 collided on the
activity retention primary key even for a valid archive. The clear is limited
to explicitly public-qualified, catalog-verified tables and never uses CASCADE.

To exercise the actual Create, Verify, Plan, and Apply code, set TEST_DATABASE_URL to
an isolated PostgreSQL 17 cluster where the test database user may create fresh
databases, and run from apps/server:

    go test -count=1 ./internal/backup -run 'TestPortableArchivesIdentifyRealForkHistory|TestConflictingOriginalBackupRejectedAtPlanning'
