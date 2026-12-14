#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
image="${1:-}"
if [ -z "$image" ]; then
  image="$(python3 deploy/fork/latest-image.py)"
fi
case "$image" in
  ghcr.io/teenkode/tilecast-server:dev-*|ghcr.io/teenkode/tilecast-server@sha256:*) ;;
  *) echo 'Use a verified image from the TeenKode fork.' >&2; exit 1 ;;
esac
export TILECAST_FORK_IMAGE="$image"
project="${COMPOSE_PROJECT_NAME:-tilecast-power-test}"
compose=(docker compose -p "$project" --env-file deploy/docker/.env -f deploy/docker/compose.yml -f deploy/fork/compose.yml)
backup="${TILECAST_BACKUP_ROOT:-/opt/tilecast-backups}/$project-$(date -u +%Y%m%dT%H%M%SZ)"
install -d -m 700 "$backup"
"${compose[@]}" exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup/database.dump"
test -s "$backup/database.dump"
cp deploy/docker/.env "$backup/server.env"
chmod 600 "$backup"/*

# Pin the existing image before pulling a potentially mutable tag.
rollback="tilecast-rollback:${project}-previous"
candidate="tilecast-rollback:${project}-candidate"
old_container="$("${compose[@]}" ps -q server)"
test -n "$old_container"
old_ref="$(docker inspect --format '{{.Config.Image}}' "$old_container")"
docker image tag "$old_ref" "$candidate"

"${compose[@]}" pull server
"${compose[@]}" up -d --no-build --wait server
python3 - "$image" <<'PY'
import pathlib, sys
path = pathlib.Path('deploy/docker/.env')
lines = [line for line in path.read_text().splitlines() if not line.startswith('TILECAST_FORK_IMAGE=')]
path.write_text('\n'.join(lines + ['TILECAST_FORK_IMAGE=' + sys.argv[1]]) + '\n')
PY
printf '%s\n' "$image" > deploy/fork/installed-image

# Never clean images before Compose reports the new server healthy.
current_id="$(docker image inspect "$image" --format '{{.Id}}')"
candidate_id="$(docker image inspect "$candidate" --format '{{.Id}}')"
old_rollback_id="$(docker image inspect "$rollback" --format '{{.Id}}' 2>/dev/null || true)"
if [ "$current_id" != "$candidate_id" ]; then
  docker image tag "$candidate" "$rollback"
fi
rollback_id="$(docker image inspect "$rollback" --format '{{.Id}}' 2>/dev/null || true)"
docker image rm "$candidate" || true

# Only remove fork references; never force removal or prune volumes.
if refs="$(docker image ls --digests --format '{{.Repository}} {{.Tag}} {{.Digest}}')"; then
  while read -r repo tag digest; do
    [ "$repo" = 'ghcr.io/teenkode/tilecast-server' ] || continue
    if [ "$tag" != '<none>' ]; then
      ref="$repo:$tag"
    elif [ "$digest" != '<none>' ]; then
      ref="$repo@$digest"
    else
      continue
    fi
    id="$(docker image inspect "$ref" --format '{{.Id}}' 2>/dev/null)" || continue
    [ "$id" != "$current_id" ] || continue
    [ "$id" != "$rollback_id" ] || continue
    # A digest reference may be required to recreate another container.
    # Docker refuses removal of in-use images without --force.
    docker image rm "$ref" || echo "Warning: could not remove $ref" >&2
  done <<< "$refs"
else
  echo 'Warning: could not list images for cleanup' >&2
fi
if [ -n "$old_rollback_id" ] && [ "$old_rollback_id" != "$current_id" ] && [ "$old_rollback_id" != "$rollback_id" ]; then
  docker image rm "$old_rollback_id" || true
fi

echo "Installed $image; database backup: $backup/database.dump"
