#!/usr/bin/env python3
"""Offline regression tests for the fork updater; no Docker daemon required."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

REPO = "ghcr.io/teenkode/tilecast-server"
OLD = REPO + "@sha256:" + "1" * 64
NEW = REPO + "@sha256:" + "2" * 64
STALE = REPO + "@sha256:" + "3" * 64
MUTABLE = REPO + ":dev-fixture"
OLD_ID = "sha256:" + "a" * 64
NEW_ID = "sha256:" + "b" * 64
STALE_ID = "sha256:" + "c" * 64
OTHER_ID = "sha256:" + "d" * 64
PG_ID = "sha256:" + "e" * 64
ROLLBACK = "tilecast-rollback:tilecast-power-test-previous"
CANDIDATE = "tilecast-rollback:tilecast-power-test-candidate"
MOCK_DOCKER = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
p = pathlib.Path(os.environ["MOCK_STATE"])
s = json.loads(p.read_text())
a = sys.argv[1:]
s["calls"].append(a)
refs = s["refs"]
candidate = s["candidate"]
code = 0

def local_image(ref):
    if ref.startswith("sha256:"):
        return ref if ref in s["images"] else None
    return refs.get(ref)

if a[0] == "compose":
    if "exec" in a:
        print("mock database dump")
        if "retag_during_backup" in s:
            refs[candidate] = s["retag_during_backup"]
    elif "ps" in a:
        print(s.get("post_container", s["container"]) if s.get("did_up") else s["container"])
    elif "pull" in a:
        refs[s["target"]] = s["target_id"]
        s["images"].append(s["target_id"])
        if "retag_during_pull" in s:
            refs[candidate] = s["retag_during_pull"]
    elif "up" in a:
        # Compose can replace a container before failing its health check.
        s["running"] = s["target_id"]
        s["did_up"] = True
        if "retag_target_after_health" in s:
            refs[s["target"]] = s["retag_target_after_health"]
        if "retag_during_health" in s:
            refs[candidate] = s["retag_during_health"]
        code = int(s["fail"])
    else:
        code = 2
elif a[0] == "inspect" and a[-1] == s["container"]:
    if "{{.Config.Image}}" in a:
        print(s["configured_ref"])
    elif any(fmt in a for fmt in (
        "{{.State.Status}} {{.State.Health.Status}} {{.Image}}",
        "{{.State.Health.Status}} {{.Image}}",
        "{{.Image}}",
    )):
        report = s["container_report"] if "{{.Image}}" in a else s.get("healthy_report", "healthy " + s["running"])
        if "{{.State.Status}} {{.State.Health.Status}} {{.Image}}" in a and report is not None:
            report = s.get("runtime_state", "running") + " " + report
        if report is None:
            code = 1
        else:
            print(report)
    else:
        code = 2
elif a[:2] == ["image", "tag"] and len(a) == 4:
    source = local_image(a[2])
    if (
        source is None or (a[3] == candidate and s.get("fail_stage_tag"))
        or (a[3] == s["rollback"] and s.get("fail_previous_tag"))
    ):
        code = 1
    else:
        refs[a[3]] = s.get("stage_tag_as", source) if a[3] == candidate else source
        if a[3] == s["rollback"]:
            s["rollback_tagged"] = True
elif a[:2] == ["image", "inspect"] and len(a) == 5 and ["--format", "{{.Id}}"] in (a[2:4], a[3:]):
    ref = a[4] if a[2] == "--format" else a[2]
    if ref == candidate and s.get("stage_reports"):
        report = s["stage_reports"].pop(0)
    elif ref == s["rollback"] and s.get("rollback_tagged") and "previous_readback" in s:
        report = s["previous_readback"]
    else:
        report = s.get("old_image_report", local_image(ref)) if ref == s["old_id"] else local_image(ref)
    if report is None:
        code = 1
    else:
        print(report)
elif a[2:4] == ["--quiet", "--no-trunc"] and a[:2] == ["image", "ls"] and len(a) == 5:
    if a[4] == s["rollback"] and "previous_listing" in s:
        if s["previous_listing"] is None:
            code = 1
        else:
            print(s["previous_listing"])
    elif a[4] in refs:
        print(refs[a[4]])
elif a == ["image", "ls", "--digests", "--format", "{{.Repository}} {{.Tag}} {{.Digest}}"]:
    for ref in list(refs):
        if "@" in ref:
            repo, digest = ref.split("@")
            print(repo, "<none>", digest)
        else:
            repo, tag = ref.rsplit(":", 1)
            print(repo, tag, "<none>")
elif a[:2] == ["image", "rm"] and len(a) == 3:
    refs.pop(a[2], None)
else:
    code = 2
p.write_text(json.dumps(s))
sys.exit(code)
'''


class UpdateTest(unittest.TestCase):
    def run_update(self, target=NEW, target_id=NEW_ID, **overrides):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fork = root / "deploy/fork"
            fork.mkdir(parents=True)
            shutil.copy(Path(__file__).with_name("update.sh"), fork)
            (root / "deploy/docker").mkdir()
            env_file = root / "deploy/docker/.env"
            env_file.write_text("TILECAST_FORK_IMAGE=" + OLD + "\n")
            docker = root / "docker"
            docker.write_text(MOCK_DOCKER)
            docker.chmod(0o755)
            state = root / "state.json"
            refs = {OLD: OLD_ID, STALE: STALE_ID, ROLLBACK: STALE_ID, "postgres:17-alpine": PG_ID}
            if overrides.pop("no_previous_tag", False):
                del refs[ROLLBACK]
            refs.update(overrides.pop("extra_refs", {}))
            initial = dict(
                refs=refs,
                images=[OLD_ID, STALE_ID, OTHER_ID, PG_ID],
                calls=[],
                running=OLD_ID,
                configured_ref=OLD,
                container="fixture-server",
                container_report=OLD_ID,
                old_id=OLD_ID,
                candidate=CANDIDATE,
                rollback=ROLLBACK,
                target=target,
                target_id=target_id,
                fail=False,
            )
            state.write_text(json.dumps(initial | overrides))
            env = {
                "PATH": str(root) + os.pathsep + os.defpath,
                "HOME": str(root),
                "MOCK_STATE": str(state),
                "TILECAST_BACKUP_ROOT": str(root / "backups"),
                "COMPOSE_PROJECT_NAME": "tilecast-power-test",
            }
            result = subprocess.run(
                ["bash", str(fork / "update.sh"), target],
                env=env,
                capture_output=True,
                text=True,
                timeout=20,
            )
            after = json.loads(state.read_text())
            after["dumps"] = [f.read_text() for f in (root / "backups").glob("*/database.dump")]
            tag_file = fork / "installed-image"
            after["installed_image"] = tag_file.read_text().strip() if tag_file.exists() else None
            return result, after, env_file.read_text()

    def assert_stopped_before_update(self, result, state, env, *, dumped=False, tagged=False, cleaned=False):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertEqual(state["running"], OLD_ID)
        self.assertEqual(state["refs"][ROLLBACK], STALE_ID)
        self.assertEqual(state["refs"][STALE], STALE_ID)
        self.assertEqual(state["refs"]["postgres:17-alpine"], PG_ID)
        self.assertNotIn(NEW, state["refs"])
        self.assertIsNone(state["installed_image"])
        self.assertEqual(env, "TILECAST_FORK_IMAGE=" + OLD + "\n")
        self.assertEqual(state["dumps"], ["mock database dump\n"] if dumped else [])
        self.assertFalse(any(c[0] == "compose" and ("pull" in c or "up" in c) for c in state["calls"]))
        changes = [c for c in state["calls"] if c[:2] in (["image", "tag"], ["image", "rm"])]
        expected = [["image", "tag", OLD_ID, CANDIDATE]] if tagged else []
        if cleaned:
            expected.append(["image", "rm", CANDIDATE])
        self.assertEqual(changes, expected)

    def assert_update_order(self, calls):
        first_tag = calls.index(["image", "tag", OLD_ID, CANDIDATE])
        inspections = [
            i for i, call in enumerate(calls)
            if call == ["image", "inspect", "--format", "{{.Id}}", CANDIDATE]
        ]
        backup = next(i for i, call in enumerate(calls) if call[0] == "compose" and "exec" in call)
        pull = next(i for i, call in enumerate(calls) if call[0] == "compose" and "pull" in call)
        self.assertLess(first_tag, inspections[0])
        self.assertLess(inspections[0], backup)
        self.assertLess(backup, inspections[1])
        self.assertLess(inspections[1], pull)
        up = next(i for i, call in enumerate(calls) if call[0] == "compose" and "up" in call)
        self.assertLess(pull, inspections[2])
        self.assertLess(inspections[2], up)

    def test_success_preserves_current_and_previous(self):
        result, state, env = self.run_update()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["refs"][ROLLBACK], OLD_ID)
        self.assertEqual(state["refs"][NEW], NEW_ID)
        self.assertEqual(state["refs"][OLD], OLD_ID)
        self.assertNotIn(STALE, state["refs"])
        self.assertNotIn(CANDIDATE, state["refs"])
        self.assertIn("postgres:17-alpine", state["refs"])
        self.assertEqual(state["dumps"], ["mock database dump\n"])
        self.assertEqual(state["installed_image"], NEW)
        self.assertEqual(env, "TILECAST_FORK_IMAGE=" + NEW + "\n")

    def test_rollback_is_running_image_not_reassigned_config_reference(self):
        result, state, _ = self.run_update(configured_ref=MUTABLE, extra_refs={MUTABLE: OTHER_ID})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["refs"][ROLLBACK], OLD_ID)
        self.assertEqual(state["running"], NEW_ID)
        self.assertTrue(any("{{.Image}}" in c for c in state["calls"]))
        self.assertFalse(any("{{.Config.Image}}" in c for c in state["calls"]))
        self.assertIn(["image", "tag", OLD_ID, ROLLBACK], state["calls"])
        self.assert_update_order(state["calls"])

    def test_running_content_remains_available_without_its_configured_tag(self):
        result, state, _ = self.run_update(configured_ref=MUTABLE)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["refs"][ROLLBACK], OLD_ID)
        self.assertNotIn(MUTABLE, state["refs"])

    def test_same_content_under_different_reference_preserves_existing_rollback(self):
        result, state, _ = self.run_update(NEW, OLD_ID, configured_ref=MUTABLE, extra_refs={MUTABLE: OTHER_ID})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["refs"][ROLLBACK], STALE_ID)
        self.assertIn(STALE, state["refs"])
        self.assertNotIn(CANDIDATE, state["refs"])

    def test_failed_health_keeps_recovery_aliases_and_skips_cleanup(self):
        result, state, env = self.run_update(fail=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(state["running"], NEW_ID)
        self.assertEqual(state["refs"][ROLLBACK], STALE_ID)
        self.assertEqual(state["refs"][CANDIDATE], OLD_ID)
        self.assertIn(STALE, state["refs"])
        self.assertFalse(any(call[:2] == ["image", "rm"] for call in state["calls"]))
        self.assertIsNone(state["installed_image"])
        self.assertEqual(env, "TILECAST_FORK_IMAGE=" + OLD + "\n")

    def test_missing_container_or_noncanonical_image_id_stops_without_mutations(self):
        for kwargs in (
            {"container": ""},
            {"container_report": None},
            {"container_report": ""},
            {"container_report": "old-id"},
            {"container_report": "sha256:" + "a" * 63},
            {"container_report": "sha256:" + "A" * 64},
            {"container_report": OLD_ID + " "},
            {"container_report": OLD_ID + "\n" + OTHER_ID},
        ):
            with self.subTest(**kwargs):
                self.assert_stopped_before_update(*self.run_update(**kwargs))

    def test_missing_or_inconsistent_local_image_stops_without_mutations(self):
        for report in (None, OTHER_ID):
            with self.subTest(report=report):
                self.assert_stopped_before_update(*self.run_update(old_image_report=report))

    def test_different_previous_staging_tag_is_not_overwritten(self):
        result, state, env = self.run_update(extra_refs={CANDIDATE: OTHER_ID})
        self.assert_stopped_before_update(result, state, env)
        self.assertEqual(state["refs"][CANDIDATE], OTHER_ID)

    def test_exact_existing_staging_tag_can_be_reused(self):
        result, state, _ = self.run_update(extra_refs={CANDIDATE: OLD_ID})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["refs"][ROLLBACK], OLD_ID)
        self.assertNotIn(["image", "tag", OLD_ID, CANDIDATE], state["calls"])
        self.assertNotIn(CANDIDATE, state["refs"])

    def test_failed_staging_tag_does_not_attempt_backup_or_pull(self):
        result, state, env = self.run_update(fail_stage_tag=True)
        self.assert_stopped_before_update(result, state, env, tagged=True)
        self.assertNotIn(CANDIDATE, state["refs"])

    def test_mismatched_new_staging_tag_is_not_trusted_or_removed(self):
        result, state, env = self.run_update(stage_tag_as=OTHER_ID)
        self.assert_stopped_before_update(result, state, env, tagged=True)
        self.assertEqual(state["refs"][CANDIDATE], OTHER_ID)

    def test_failed_staging_check_may_clear_only_its_own_matching_tag(self):
        result, state, env = self.run_update(stage_reports=[None])
        self.assert_stopped_before_update(result, state, env, tagged=True, cleaned=True)
        self.assertNotIn(CANDIDATE, state["refs"])
        result, state, env = self.run_update(stage_reports=[None], extra_refs={CANDIDATE: OLD_ID})
        self.assert_stopped_before_update(result, state, env)
        self.assertEqual(state["refs"][CANDIDATE], OLD_ID)

    def test_staging_alias_is_rechecked_if_it_moves_during_backup(self):
        result, state, env = self.run_update(retag_during_backup=OTHER_ID)
        self.assert_stopped_before_update(result, state, env, dumped=True, tagged=True)
        self.assertEqual(state["refs"][CANDIDATE], OTHER_ID)

    def test_staging_alias_is_rechecked_after_pull_before_container_replace(self):
        result, state, env = self.run_update(retag_during_pull=OTHER_ID)
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertEqual(state["running"], OLD_ID)
        self.assertEqual(state["refs"][NEW], NEW_ID)
        self.assertEqual(state["refs"][CANDIDATE], OTHER_ID)
        self.assertEqual(state["refs"][ROLLBACK], STALE_ID)
        self.assertIsNone(state["installed_image"])
        self.assertEqual(env, "TILECAST_FORK_IMAGE=" + OLD + "\n")
        self.assertFalse(any(c[0] == "compose" and "up" in c for c in state["calls"]))
        self.assertFalse(any(c[:2] == ["image", "rm"] for c in state["calls"]))

    def test_rollback_promotion_never_reads_mutable_staging_alias_as_source(self):
        result, state, _ = self.run_update(retag_during_health=OTHER_ID)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["refs"][ROLLBACK], OLD_ID)
        self.assertEqual(state["refs"][CANDIDATE], OTHER_ID)
        self.assertNotIn(["image", "rm", CANDIDATE], state["calls"])

    def assert_no_post_health_persistence_or_cleanup(self, result, state, env, *, running=NEW_ID):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertEqual(state["running"], running)
        self.assertEqual(state["refs"][CANDIDATE], OLD_ID)
        self.assertEqual(state["refs"][STALE], STALE_ID)
        self.assertEqual(state["refs"]["postgres:17-alpine"], PG_ID)
        self.assertIsNone(state["installed_image"])
        self.assertEqual(env, "TILECAST_FORK_IMAGE=" + OLD + "\n")
        self.assertFalse(any(c[:2] == ["image", "rm"] for c in state["calls"]))

    def test_cleanup_protects_running_content_when_configured_target_is_retagged(self):
        active_ref = REPO + "@sha256:" + "4" * 64
        for retag in (OTHER_ID, STALE_ID):
            with self.subTest(retag=retag):
                result, state, env = self.run_update(
                    MUTABLE,
                    retag_target_after_health=retag,
                    extra_refs={active_ref: NEW_ID},
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(state["running"], NEW_ID)
                self.assertEqual(state["refs"].get(active_ref), NEW_ID)
                self.assertEqual(state["refs"].get(MUTABLE), retag)
                self.assertEqual(state["refs"][ROLLBACK], OLD_ID)
                self.assertNotIn(STALE, state["refs"])
                self.assertNotIn(CANDIDATE, state["refs"])
                self.assertNotIn(["image", "rm", retag], state["calls"])
                self.assertEqual(env, "TILECAST_FORK_IMAGE=" + MUTABLE + "\n")

    def test_unknown_or_unhealthy_active_server_retains_rollback_evidence(self):
        for overrides in (
            {"post_container": ""},
            {"healthy_report": None},
            {"healthy_report": "starting " + NEW_ID},
            {"runtime_state": "paused"},
            {"healthy_report": "healthy b"},
            {"healthy_report": "healthy " + NEW_ID + " "},
        ):
            with self.subTest(**overrides):
                result, state, env = self.run_update(**overrides)
                self.assert_no_post_health_persistence_or_cleanup(result, state, env)
                self.assertEqual(state["refs"][ROLLBACK], STALE_ID)
                self.assertNotIn(["image", "tag", OLD_ID, ROLLBACK], state["calls"])

    def test_previous_must_read_back_before_cleanup_or_persistence(self):
        for report in (None, OTHER_ID, "unverifiable"):
            with self.subTest(report=report):
                result, state, env = self.run_update(previous_readback=report)
                self.assert_no_post_health_persistence_or_cleanup(result, state, env)
                self.assertIn(["image", "tag", OLD_ID, ROLLBACK], state["calls"])

    def test_failed_previous_promotion_is_not_recorded_as_success(self):
        result, state, env = self.run_update(fail_previous_tag=True)
        self.assert_no_post_health_persistence_or_cleanup(result, state, env)
        self.assertEqual(state["refs"][ROLLBACK], STALE_ID)

    def test_same_content_with_provably_absent_previous_tag_is_allowed(self):
        result, state, env = self.run_update(NEW, OLD_ID, no_previous_tag=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state["running"], OLD_ID)
        self.assertNotIn(ROLLBACK, state["refs"])
        self.assertNotIn(CANDIDATE, state["refs"])
        self.assertEqual(env, "TILECAST_FORK_IMAGE=" + NEW + "\n")

    def test_same_content_keeps_staging_when_previous_tag_cannot_be_verified(self):
        for overrides in (
            {"previous_listing": None},
            {"previous_listing": "not-an-image-id"},
            {"rollback_tagged": True, "previous_readback": None},
            {"rollback_tagged": True, "previous_readback": "not-an-image-id"},
            {"rollback_tagged": True, "previous_readback": OTHER_ID},
        ):
            with self.subTest(**overrides):
                result, state, env = self.run_update(NEW, OLD_ID, **overrides)
                self.assert_no_post_health_persistence_or_cleanup(result, state, env, running=OLD_ID)
                self.assertEqual(state["refs"][ROLLBACK], STALE_ID)
                self.assertNotIn(["image", "tag", OLD_ID, ROLLBACK], state["calls"])


if __name__ == "__main__":
    unittest.main()
