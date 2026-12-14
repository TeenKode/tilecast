#!/usr/bin/env python3
"""Offline regression tests for the fork updater; no Docker daemon required."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

REPO = 'ghcr.io/teenkode/tilecast-server'
OLD = REPO + '@sha256:old'
NEW = REPO + '@sha256:new'
STALE = REPO + '@sha256:stale'
ROLLBACK = 'tilecast-rollback:tilecast-power-test-previous'
CANDIDATE = 'tilecast-rollback:tilecast-power-test-candidate'
MOCK_DOCKER = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
p = pathlib.Path(os.environ['MOCK_STATE'])
s = json.loads(p.read_text())
a = sys.argv[1:]
s['calls'].append(a)
refs = s['refs']
code = 0
if a[0] == 'compose':
    if 'exec' in a: print('mock database dump')
    elif 'ps' in a: print('server-container')
    elif 'pull' in a: refs[s['target']] = s['target_id']
    elif 'up' in a:
        if s['fail']: code = 1
        else: s['running'] = s['target']
    else: code = 2
elif a[0] == 'inspect': print(s['running'])
elif a[:2] == ['image', 'tag']:
    refs[a[3]] = refs[a[2]]
elif a[:2] == ['image', 'inspect']:
    if a[2] in refs: print(refs[a[2]])
    else: code = 1
elif a[:2] == ['image', 'ls']:
    for ref in list(refs):
        if '@' in ref:
            repo, digest = ref.split('@')
            print(repo, '<none>', digest)
        else:
            repo, tag = ref.rsplit(':', 1)
            print(repo, tag, '<none>')
elif a[:2] == ['image', 'rm']:
    refs.pop(a[2], None)
else: code = 2
p.write_text(json.dumps(s))
sys.exit(code)
'''


class UpdateTest(unittest.TestCase):
    def run_update(self, target=NEW, target_id='new-id', fail=False):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fork = root / 'deploy/fork'
            fork.mkdir(parents=True)
            shutil.copy(Path(__file__).with_name('update.sh'), fork)
            (root / 'deploy/docker').mkdir()
            env_file = root / 'deploy/docker/.env'
            env_file.write_text('TILECAST_FORK_IMAGE=' + OLD + '\n')
            docker = root / 'docker'
            docker.write_text(MOCK_DOCKER)
            docker.chmod(0o755)
            state = root / 'state.json'
            state.write_text(json.dumps(dict(refs={OLD: 'old-id', STALE: 'stale-id', ROLLBACK: 'stale-id', 'postgres:17-alpine': 'pg-id'}, calls=[], running=OLD, target=target, target_id=target_id, fail=fail)))
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'], MOCK_STATE=str(state), TILECAST_BACKUP_ROOT=str(root / 'backups'), COMPOSE_PROJECT_NAME='tilecast-power-test')
            result = subprocess.run(['bash', str(fork / 'update.sh'), target], env=env, capture_output=True, text=True)
            return result, json.loads(state.read_text()), env_file.read_text()

    def test_success_preserves_current_and_previous(self):
        result, state, env = self.run_update()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state['refs'][ROLLBACK], 'old-id')
        self.assertEqual(state['refs'][NEW], 'new-id')
        self.assertEqual(state['refs'][OLD], 'old-id')
        self.assertNotIn(STALE, state['refs'])
        self.assertNotIn(CANDIDATE, state['refs'])
        self.assertIn('postgres:17-alpine', state['refs'])
        self.assertIn(NEW, env)

    def test_same_image_preserves_existing_rollback(self):
        result, state, _ = self.run_update(OLD, 'old-id')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(state['refs'][ROLLBACK], 'stale-id')
        self.assertIn(STALE, state['refs'])
        self.assertNotIn(CANDIDATE, state['refs'])

    def test_failed_update_does_not_clean_images(self):
        result, state, env = self.run_update(fail=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(state['refs'][ROLLBACK], 'stale-id')
        self.assertEqual(state['refs'][CANDIDATE], 'old-id')
        self.assertIn(STALE, state['refs'])
        self.assertFalse(any(call[:2] == ['image', 'rm'] for call in state['calls']))
        self.assertIn(OLD, env)


if __name__ == '__main__':
    unittest.main()
