#!/usr/bin/env bash
# CI only. A published Development image and a locally built candidate share
# synthetic volumes on a private, disposable GitHub runner. Never use a live stack.
set -euo pipefail
umask 077

fail() { printf '%s\n' "$1" >&2; exit 1; }

if [[ "${GITHUB_ACTIONS:-}" != true || "${RUNNER_ENVIRONMENT:-}" != github-hosted ||
      "${RUNNER_OS:-}" != Linux || "${GITHUB_EVENT_NAME:-}" != pull_request ||
      "${GITHUB_REPOSITORY:-}" != TeenKode/tilecast ||
      ! "${GITHUB_RUN_ID:-}" =~ ^[0-9]+$ || ! "${GITHUB_RUN_ATTEMPT:-}" =~ ^[0-9]+$ ]]; then
  fail 'This proof runs only on the owned pull request in a disposable GitHub-hosted Linux runner.'
fi

cd "$(git rev-parse --show-toplevel)"
commit="$(git rev-parse HEAD)"
tree="$(git rev-parse HEAD^{tree})"
[[ "$commit" == "${CANDIDATE_COMMIT:?Set the exact candidate source commit}" && "$commit" =~ ^[0-9a-f]{40}$ ]] ||
  fail 'The candidate image must identify the exact pull-request source.'
# Published fork v1.0.1-dev.33. Keep the immutable registry digest.
old_commit=a25fd5051847243728f172f2c63b5849edfd3617
old_image=ghcr.io/teenkode/tilecast-server@sha256:e831162c04fb8d96859a23125fa567235b0e37aee61672c848785fff190ace07
new_image="tilecast-compose-ci:candidate-$commit"
primary="tilecast-compose-ci-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}"
rollback="$primary-rollback"
work="$(mktemp -d "${RUNNER_TEMP:?Missing GitHub runner temp directory}/tilecast-compose-proof.XXXXXXXX")"
mkdir "$work/docker-home"
phase='prepare test images'
trap 'rc=$?; if [ "$rc" -ne 0 ]; then printf "Fork Compose proof failed during %s (exit %s).\n" "$phase" "$rc" >&2; fi' EXIT

# Use the VM's default local Docker context, not the caller's ambient context,
# credentials, or variables from a deployment. No container gets the Docker socket.
isolated=(env -i "PATH=$PATH" "HOME=$work/docker-home")
docker_local() { "${isolated[@]}" docker --context default "$@"; }
image_id() { docker_local image inspect --format '{{.Id}}' "$1"; }

docker_local pull --platform linux/amd64 "$old_image"
docker_local pull --platform linux/amd64 postgres:17-alpine
postgres_image="$(docker_local image inspect --format '{{index .RepoDigests 0}}' postgres:17-alpine)"
[[ "$postgres_image" =~ ^(docker\.io/library/)?postgres@sha256:[0-9a-f]{64}$ ]] ||
  fail 'Did not get an exact PostgreSQL image digest.'
for image in "$old_image" "$new_image" "$postgres_image"; do
  [[ "$(docker_local image inspect --format '{{.Os}}/{{.Architecture}}' "$image")" == linux/amd64 ]]
  [[ "$(image_id "$image")" =~ ^sha256:[0-9a-f]{64}$ ]]
done

cat > "$work/fixture.env" <<'ENV'
POSTGRES_USER=compose_fixture
POSTGRES_DB=compose_fixture
POSTGRES_PASSWORD=synthetic-local-compose-only
TILECAST_PUBLIC_URL=http://127.0.0.1:8080
TILECAST_COOKIE_SECURE=false
TILECAST_MDNS_ENABLED=false
TILECAST_FONT_CATALOG_ENABLED=false
TILECAST_MOSAIC_DISABLED=true
ENV
cat > "$work/isolation.yml" <<'YAML'
services:
  server:
    ports: !reset []
    restart: "no"
  postgres:
    image: ${TILECAST_CI_POSTGRES_IMAGE:?Pin the local PostgreSQL image}
    restart: "no"
networks:
  default:
    internal: true
YAML

compose() {
  "${isolated[@]}" "TILECAST_FORK_IMAGE=$server_image" "TILECAST_CI_POSTGRES_IMAGE=$postgres_image" \
    docker --context default compose --project-name "$project" --env-file "$work/fixture.env" \
    -f deploy/docker/compose.yml -f deploy/fork/compose.yml -f "$work/isolation.yml" "$@"
}
assert_config() {
  compose config --format json | jq -e --arg server "$server_image" --arg pg "$postgres_image" --arg project "$project" '
    def disposable($volume; $target):
      (.networks // {default:null} | keys) == ["default"]
      and (.network_mode // "") == ""
      and (.privileged // false) == false
      and (.ports // [] | length) == 0
      and (.volumes_from // [] | length) == 0
      and ([.volumes[] | [.type, .source, .target]] == [["volume", $volume, $target]])
      and .logging.driver == "json-file"
      and .logging.options["max-size"] == "10m"
      and .logging.options["max-file"] == "3";
    .services.server.image == $server and .services.postgres.image == $pg
    and (.services.server | disposable("tilecast_data"; "/data"))
    and (.services.postgres | disposable("postgres_data"; "/var/lib/postgresql/data"))
    and (.services.server.depends_on | keys) == ["postgres"]
    and (.services.postgres.depends_on // {} | length) == 0
    and (.networks | keys) == ["default"] and .networks.default.internal == true
    and .networks.default.name == ($project + "_default")
    and .volumes.tilecast_data.name == ($project + "_tilecast_data")
    and .volumes.postgres_data.name == ($project + "_postgres_data")
    and ([.networks.default, .volumes.tilecast_data, .volumes.postgres_data] | all(.external != true))
  ' >/dev/null
}
assert_new_project() {
  local containers volumes networks name
  containers="$(docker_local ps -aq --filter "label=com.docker.compose.project=$project")"
  volumes="$(docker_local volume ls --format '{{.Name}}')"
  networks="$(docker_local network ls --format '{{.Name}}')"
  [[ -z "$containers" ]] || fail 'The disposable Compose project already has a container.'
  for name in "${project}_tilecast_data" "${project}_postgres_data"; do
    if grep -Fxq -- "$name" <<< "$volumes"; then
      fail 'A disposable Compose volume name already exists.'
    fi
  done
  if grep -Fxq -- "${project}_default" <<< "$networks"; then
    fail 'The disposable Compose network name already exists.'
  fi
}
up() { compose up -d --no-build --pull never --wait --wait-timeout 150 "$@"; }
db() {
  compose exec -T postgres sh -ceu '
    exec psql -XqAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" "$@"
  ' sh "$@"
}
# Only return specific fields from Docker inspection. Do not dump environment data.
assert_container() {
  local service="$1" image="$2" mount_point="$3" volume="$4" container
  container="$(compose ps --all -q "$service")"
  [[ -n "$container" ]]
  [[ "$(docker_local inspect --format '{{len .HostConfig.PortBindings}}' "$container")" == 0 ]]
  [[ "$(docker_local inspect --format '{{.Image}}' "$container")" == "$(image_id "$image")" ]]
  [[ "$(docker_local inspect --format '{{index .Config.Labels "com.docker.compose.project"}}' "$container")" == "$project" ]]
  [[ "$(docker_local inspect --format '{{.HostConfig.LogConfig.Type}} {{index .HostConfig.LogConfig.Config "max-size"}} {{index .HostConfig.LogConfig.Config "max-file"}}' "$container")" == "json-file 10m 3" ]]
  local template="{{range .Mounts}}{{if eq .Destination \"$mount_point\"}}{{.Type}} {{.Name}}{{end}}{{end}}"
  [[ "$(docker_local inspect --format "$template" "$container")" == "volume $volume" ]]
  [[ "$(docker_local volume inspect --format '{{index .Labels "com.docker.compose.project"}}' "$volume")" == "$project" ]]
}
assert_stack() {
  assert_container server "$server_image" /data "${project}_tilecast_data"
  assert_container postgres "$postgres_image" /var/lib/postgresql/data "${project}_postgres_data"
  [[ "$(docker_local network inspect --format '{{.Internal}} {{index .Labels "com.docker.compose.project"}}' "${project}_default")" == "true $project" ]]
}
assert_v138() {
  [[ "$(db -c 'SELECT max(version_id) FROM goose_db_version WHERE is_applied')" == 138 ]]
  [[ "$(db -c "SELECT to_regclass('public.mosaic_state') IS NULL AND to_regclass('public.tilecast_fork_compat_v1') IS NULL")" == t ]]
}

owner_password="$(openssl rand -hex 24)"
login_json="$(jq -cn --arg password "$owner_password" '{username:"compose-owner",password:$password}')"
seed_owner() {
  local payload
  payload="$(jq -cn --arg password "$owner_password" \
    '{organizationName:"Fork Compose fixture",ownerName:"Compose Owner",username:"compose-owner",password:$password}')"
  compose exec -T server wget -q -O /dev/null --timeout=10 --header='Content-Type: application/json' \
    --post-data="$payload" http://127.0.0.1:8080/api/v1/auth/setup ||
    fail 'Could not create the synthetic Owner account.'
}
assert_server() {
  local wanted_commit="$1" wanted_version="$2" wanted_schema="$3" cookie
  compose exec -T server wget -S -O /dev/null --timeout=10 --header='Content-Type: application/json' \
    --post-data="$login_json" http://127.0.0.1:8080/api/v1/auth/login \
    > /dev/null 2> "$work/login-headers" || fail 'Could not sign in the synthetic Owner account.'
  cookie="$(sed -nE 's/^[[:space:]]*Set-Cookie:[[:space:]]*(tilecast_session=[^;[:space:]]+).*$/\1/p' "$work/login-headers")"
  [[ "$cookie" =~ ^tilecast_session=[A-Za-z0-9_-]+$ ]] || fail 'Missing a single synthetic session cookie.'
  compose exec -T server wget -q -O - --timeout=10 --header="Cookie: $cookie" \
    http://127.0.0.1:8080/api/v1/system/status |
    jq -e --arg commit "$wanted_commit" --arg version "$wanted_version" --arg schema "$wanted_schema" '
      .data | .buildCommit == $commit and .channel == "development" and .tilecastVersion == $version
      and (.database.migrationVersion | tostring) == $schema and (.database.postgresVersion | startswith("17."))
    ' >/dev/null
}

media_rel=media/originals/16820000-0000-4000-8000-000000000003/original.png
# A generated 1x1 RGBA PNG, with no production content.
base64 -d > "$work/fixture.png" <<'PNG'
iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGPgUbL4DwACCgFmeGgpMwAAAABJRU5ErkJggg==
PNG
png_sha="$(sha256sum "$work/fixture.png" | cut -d' ' -f1)"
png_size="$(wc -c < "$work/fixture.png")"
fixture_sql=deploy/fork/ci/compose-fixture.sql
snapshot() { db -v seed_fixture=false -f - < "$fixture_sql" | jq -Se 'objects'; }
assert_state() {
  local installation
  snapshot > "$work/current.json"
  cmp -s "$work/baseline.json" "$work/current.json" || fail 'The persisted fixture state changed.'
  installation="$(jq -er '.installation' "$work/baseline.json")"
  compose exec -T server wget -q -O - --timeout=10 http://127.0.0.1:8080/api/v1/system/identity |
    jq -e --arg expected "$installation" '.data.installationId == $expected' >/dev/null
  [[ "$(compose exec -T server sha256sum "/data/$media_rel" | cut -d' ' -f1)" == "$png_sha" ]] ||
    fail 'The media bytes in the Server volume changed.'
}

phase='start the pinned old Server and seed version 138'
project="$primary"
server_image="$old_image"
assert_new_project
assert_config
up server
assert_stack
postgres_container="$(compose ps -q postgres)"
assert_v138
seed_owner
assert_server "$old_commit" 1.0.1-dev.33 138
compose exec -T server sh -ceu 'file="/data/$1"; mkdir -p "${file%/*}"; cat > "$file"' sh "$media_rel" < "$work/fixture.png"
db -v seed_fixture=true -v png_sha256="$png_sha" -v png_size="$png_size" -f - < "$fixture_sql" |
  jq -Se --arg hash "$png_sha" --argjson size "$png_size" '
    select(.start == "06:00:17" and .end == "06:05:43" and .days == [1,3,5]
      and .countdown_time == "10:00:37" and .credential_intact
      and .media_sha256 == $hash and .variant_sha256 == $hash
      and .media_size == $size and .variant_size == $size and .media_status == "ready"
      and .application == "org.tilecast.player.test" and .channel == "beta"
      and .release_verification == "verified_manifest" and .release_cache == "missing" and .release_tuple_intact)
  ' > "$work/baseline.json"
assert_state

phase='checkpoint PostgreSQL and the stopped Server data volume'
compose stop -t 30 server
compose exec -T postgres sh -ceu 'exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$work/postgres.dump"
compose exec -T postgres pg_restore --list < "$work/postgres.dump" >/dev/null
docker_local run --rm --pull never --network none --user 0:0 \
  --mount "type=volume,source=${primary}_tilecast_data,target=/snapshot,readonly" \
  --entrypoint tar "$postgres_image" -C /snapshot -cf - . > "$work/data.tar"
tar -tf "$work/data.tar" | grep -Fx "./$media_rel" >/dev/null
(cd "$work"; sha256sum postgres.dump data.tar > checkpoint.sha256)

assert_candidate() {
  assert_stack
  [[ "$(compose ps -q postgres)" == "$postgres_container" ]]
  assert_server "$commit" 0.0.0-dev 169
  [[ "$(db -c "SELECT origin || ':' || adopted_at FROM tilecast_fork_compat_v1")" == fork:138 ]]
  [[ "$(db -c "SELECT consent FROM mosaic_state WHERE singleton")" == pending ]]
  [[ "$(db -c "SELECT configuration->>'targetTime' FROM plugin_instances
                WHERE id='16820000-0000-4000-8000-000000000009' AND plugin_id='countdown_bar'")" == 10:00:37 ]]
  assert_state
}

phase='upgrade the same PostgreSQL and media volumes'
server_image="$new_image"
assert_config
up server
assert_candidate
phase='cold restart the candidate'
compose stop -t 30 server
up server
assert_candidate
compose stop -t 30 server

phase='restore the old checkpoint into new volumes before booting the old Server'
project="$rollback"
server_image="$old_image"
assert_new_project
assert_config
(cd "$work"; sha256sum --check --status checkpoint.sha256)
up postgres
[[ "$(db -c "SELECT count(*) FROM pg_tables WHERE schemaname='public'")" == 0 ]]
compose exec -T postgres sh -ceu '
  exec pg_restore --exit-on-error --single-transaction -U "$POSTGRES_USER" -d "$POSTGRES_DB"
' < "$work/postgres.dump"
assert_v138
snapshot > "$work/restored.json"
cmp -s "$work/baseline.json" "$work/restored.json" || fail 'The pre-boot rollback database does not match the checkpoint.'

compose create --no-build --pull never server
assert_container server "$old_image" /data "${rollback}_tilecast_data"
rollback_container="$(compose ps --all -q server)"
[[ "$(docker_local inspect --format '{{.State.Status}}' "$rollback_container")" == created ]] ||
  fail 'The rollback Server must not start before both volumes are restored.'
docker_local run --rm --interactive --pull never --network none --user 0:0 \
  --mount "type=volume,source=${rollback}_tilecast_data,target=/snapshot" \
  --entrypoint sh "$postgres_image" -ceu '
    files="$(find /snapshot -type f -print)"
    test -z "$files"
    exec tar -C /snapshot -xpf -
  ' < "$work/data.tar"
up server
assert_stack
assert_server "$old_commit" 1.0.1-dev.33 138
assert_state
phase='cold restart the restored v138 Server'
compose stop -t 30 server
up server
assert_stack
assert_v138
assert_server "$old_commit" 1.0.1-dev.33 138
assert_state

{
  printf '### Fork Compose migration and rollback\n\n'
  printf 'Candidate commit: `%s`; tree: `%s`.\n\n' "$commit" "$tree"
  printf 'Old fixture image: `%s`. PostgreSQL image: `%s`.\n\n' "$old_image" "$postgres_image"
  printf 'Pinned old image, v138 → v169 (cold restart) → fresh-volume v138 restore (cold restart).\n'
  printf 'Verified original Server/screen/credential IDs, playlist and schedule seconds, Countdown import seconds, media hash and synthetic TEST metadata.\n'
  printf 'The private fixture contained no real playback devices, APKs, production data or release credentials.\n'
} >> "${GITHUB_STEP_SUMMARY:?Missing GitHub summary path}"
