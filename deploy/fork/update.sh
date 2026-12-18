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

fail() { printf '%s\n' "$1" >&2; exit 1; }
image_id() { docker image inspect --format '{{.Id}}' "$1"; }
image_id_pattern='sha256:[0123456789abcdef]{64}'

rollback="tilecast-rollback:${project}-previous"
candidate="tilecast-rollback:${project}-candidate"
old_container="$("${compose[@]}" ps -q server)"
# The configured reference may point to different bytes than this container.
if [ -z "$old_container" ] ||
   ! old_id="$(docker inspect --type container --format '{{.Image}}' "$old_container")" ||
   ! [[ "$old_id" =~ ^$image_id_pattern$ ]]; then
  fail 'Cannot identify the running server image by its full SHA-256 ID. No update attempted.'
fi
if ! present_id="$(image_id "$old_id")" || [ "$present_id" != "$old_id" ]; then
  fail 'The running server image is not available locally with its expected ID. No update attempted.'
fi

# Keep recovery evidence from an earlier failed update; reuse only an exact match.
existing_candidate="$(docker image ls --quiet --no-trunc "$candidate")" ||
  fail 'Cannot determine whether a rollback staging tag already exists. No update attempted.'
if [ -n "$existing_candidate" ] && [ "$existing_candidate" != "$old_id" ]; then
  fail 'An existing rollback staging tag points to another image. Leave it in place and resolve it before retrying.'
fi
created_candidate=0
if [ -z "$existing_candidate" ]; then
  docker image tag "$old_id" "$candidate" || fail 'Could not stage the exact running server image.'
  created_candidate=1
fi

verify_candidate() {
  if [ "$(image_id "$candidate" 2>/dev/null || true)" = "$old_id" ]; then
    return
  fi
  # Remove only a tag we created that still resolves to the image we tagged.
  # A tag with an unknown or different ID is not ours to remove.
  if [ "$created_candidate" -eq 1 ] && [ "$(image_id "$candidate" 2>/dev/null || true)" = "$old_id" ]; then
    docker image rm "$candidate" || true
  fi
  fail 'Could not verify the rollback staging image. The server was not replaced.'
}
verify_candidate

backup="${TILECAST_BACKUP_ROOT:-/opt/tilecast-backups}/$project-$(date -u +%Y%m%dT%H%M%SZ)"
install -d -m 700 "$backup"
"${compose[@]}" exec -T postgres sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup/database.dump"
test -s "$backup/database.dump"
cp deploy/docker/.env "$backup/server.env"
chmod 600 "$backup"/*

verify_candidate
"${compose[@]}" pull server
verify_candidate
"${compose[@]}" up -d --no-build --wait server

# The requested tag can move. Retention follows the healthy container bytes.
healthy_pattern="^running healthy ($image_id_pattern)$"
if ! running_container="$("${compose[@]}" ps -q server)" || [ -z "$running_container" ] ||
   ! health_image="$(docker inspect --type container --format '{{.State.Status}} {{.State.Health.Status}} {{.Image}}' "$running_container")" ||
   ! [[ "$health_image" =~ $healthy_pattern ]]; then
  fail 'The server may have changed, but its healthy image ID could not be confirmed. Recovery evidence and configuration were retained.'
fi
current_id="${BASH_REMATCH[1]}"

# An empty exact listing is absence. An unreadable existing tag is not.
if ! previous_listing="$(docker image ls --quiet --no-trunc "$rollback")"; then
  fail 'The server started, but the previous image tag could not be listed. Staging and configuration were retained.'
fi
old_rollback_id=
if [ -n "$previous_listing" ]; then
  if ! [[ "$previous_listing" =~ ^$image_id_pattern$ ]] ||
     ! old_rollback_id="$(image_id "$rollback")" ||
     [ "$old_rollback_id" != "$previous_listing" ]; then
    fail 'The server started, but the existing previous image tag could not be verified. Staging and configuration were retained.'
  fi
fi
rollback_id="$old_rollback_id"
if [ "$current_id" != "$old_id" ]; then
  docker image tag "$old_id" "$rollback" ||
    fail 'The server started, but the previous image could not be tagged. Recovery evidence and configuration were retained.'
  if ! rollback_id="$(image_id "$rollback")" || [ "$rollback_id" != "$old_id" ]; then
    fail 'The server started, but the previous image tag could not be verified. No image cleanup or configuration change was made.'
  fi
fi

python3 - "$image" <<'PY'
import pathlib, sys
path = pathlib.Path('deploy/docker/.env')
lines = [line for line in path.read_text().splitlines() if not line.startswith('TILECAST_FORK_IMAGE=')]
path.write_text('\n'.join(lines + ['TILECAST_FORK_IMAGE=' + sys.argv[1]]) + '\n')
PY
printf '%s\n' "$image" > deploy/fork/installed-image

if [ "$(image_id "$candidate" 2>/dev/null || true)" = "$old_id" ]; then
  docker image rm "$candidate" || true
fi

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
    # Keep the requested configuration reference as well as the actual image.
    [ "$ref" != "$image" ] || continue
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
# An ID removal must not remove the configured tag if it moved after startup.
configured_id="$(image_id "$image" 2>/dev/null || true)"
if [ -n "$old_rollback_id" ] && [ -n "$configured_id" ] &&
   [ "$old_rollback_id" != "$current_id" ] && [ "$old_rollback_id" != "$rollback_id" ] &&
   [ "$old_rollback_id" != "$configured_id" ]; then
  docker image rm "$old_rollback_id" || true
fi

echo "Installed $image (running $current_id); database backup: $backup/database.dump"
