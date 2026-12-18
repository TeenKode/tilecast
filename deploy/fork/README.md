## Fork update and disk usage

Run `bash deploy/fork/update.sh` from the checkout to install the latest verified fork build. An explicit verified fork image reference can also be supplied as the first argument.

The updater pins the running container's exact local image ID and makes a database backup before pulling the new image. It stops before replacing the server if it cannot verify the rollback staging tag. It leaves an existing staging tag for a different image in place rather than overwriting recovery evidence. After Compose reports the server healthy, the updater checks its running image ID and verifies the preceding image at `tilecast-rollback:<project>-previous` before it records the update or removes old references. If verification fails after startup, it leaves the staging tag and prior configuration in place without deleting older references. Reinstalling the same image retains the existing previous tag. An unreadable previous tag is not treated as absent. Older fork image references are removed without force; failed removals are reported. A failed health check leaves the staged image available and does not remove older references. The updater does not remove volumes, database backups, or PostgreSQL images.

The previous image is a local recovery aid, not an automatic rollback. Database migrations may require restoring the matching database backup before starting an older server. Before testing the integration, follow the [backup, pilot and manual Linux reinstall checklist](integration-acceptance.md).

The fork Compose override caps JSON logs for the server and PostgreSQL at 10 MB per file and three files per container. Existing containers need to be recreated with the same Compose project and environment to apply these settings. No volume removal is needed.

Run `python3 deploy/fork/test_update.py -v` for offline regression tests using a simulated Docker CLI. These tests do not replace a real Docker Compose deployment test.
