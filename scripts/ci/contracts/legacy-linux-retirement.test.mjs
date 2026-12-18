import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { spawnSync } from "node:child_process";
import {
  existsSync,
  chmodSync,
  readFileSync,
  statSync,
  symlinkSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

const installer =
  "apps/server/internal/httpapi/install/install-tilecast-player.sh";

test("Legacy Linux publishing workflows are retired", () => {
  assert.equal(existsSync(".github/workflows/linux-player-release.yml"), false);
  assert.equal(
    existsSync(".github/workflows/bootstrap-player-releases-0.17.0-0.5.0.yml"),
    false,
  );
});

test("Legacy recovery refuses a clean host before downloading or writing anything", () => {
  const dir = mkdtempSync(join(tmpdir(), "tilecast-legacy-retirement-"));
  try {
    const bin = join(dir, "bin");
    const home = join(dir, "home");
    const download = join(dir, "download-attempt");
    mkdirSync(bin);
    mkdirSync(home);
    for (const [name, body] of Object.entries({
      id: 'if [ "$1" = "-u" ]; then echo 0; fi',
      uname: "echo x86_64",
      getent: 'printf "kiosk:x:1000:1000::%s:/bin/bash\\n" "$TEST_HOME"',
      curl: 'touch "$TEST_DOWNLOAD"; exit 1',
    })) {
      writeFileSync(join(bin, name), "#!/bin/bash\n" + body + "\n", {
        mode: 0o755,
      });
    }
    const run = (...args) =>
      spawnSync("bash", [installer, "--user", "kiosk", ...args], {
        encoding: "utf8",
        env: {
          ...process.env,
          PATH: bin + ":" + process.env.PATH,
          TEST_HOME: home,
          TEST_DOWNLOAD: download,
        },
      });
    const fresh = run();
    assert.equal(fresh.status, 1);
    assert.match(
      fresh.stderr,
      /Legacy Linux is retired; new installations use Tilecast Edge/,
    );
    assert.equal(existsSync(download), false);
    assert.equal(existsSync(join(home, "tilecast")), false);
    assert.equal(run("--create-user").status, 2);
    assert.equal(existsSync(download), false);

    // Existing installations can still request metadata for their exact bytes.
    mkdirSync(join(home, "tilecast"));
    writeFileSync(
      join(home, "tilecast", "tilecast-player.AppImage"),
      "existing",
    );
    const existing = run();
    assert.equal(existing.status, 1);
    assert.match(existing.stderr, /Recovery only/);
    assert.equal(existsSync(download), true);
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
});

test("retired Linux recovery identifies only the installed fixture, never writes or downloads a player", () => {
  const root = mkdtempSync(join(tmpdir(), "tilecast-legacy-pin-"));
  try {
    const bin = join(root, "commands"),
      home = join(root, "fixture-home"),
      log = join(root, "requests");
    const app = join(home, "tilecast", "tilecast-player.AppImage");
    mkdirSync(bin);
    mkdirSync(join(home, "tilecast"), { recursive: true });
    mkdirSync(join(home, ".config/systemd/user"), { recursive: true });
    writeFileSync(
      join(home, ".config/systemd/user/tilecast-player.service"),
      "fixture unit",
    );
    for (const [name, body] of Object.entries({
      id: 'if [ "$1" = "-u" ]; then echo 1000; fi',
      uname: "echo x86_64",
      getent: 'printf "kiosk:x:1000:1000::%s:/bin/false\\n" "$TEST_HOME"',
      curl: 'printf "%s\\n" "$*" >> "$TEST_REQUESTS"; printf "%s" "$TEST_METADATA"',
    }))
      writeFileSync(join(bin, name), "#!/bin/bash\n" + body + "\n", {
        mode: 0o755,
      });
    const bytes = "not-an-executable: synthetic legacy payload",
      sha = createHash("sha256").update(bytes).digest("hex");
    const run = (meta) =>
      spawnSync("bash", [installer, "--user", "kiosk", "--check-only"], {
        encoding: "utf8",
        env: {
          ...process.env,
          PATH: bin + ":" + process.env.PATH,
          TEST_HOME: home,
          TEST_REQUESTS: log,
          TEST_METADATA: JSON.stringify({ data: meta }),
        },
      });
    const good = {
      versionName: "fixture",
      sizeBytes: Buffer.byteLength(bytes),
      sha256: sha,
    };
    assert.equal(
      run(good).status,
      1,
      "unit alone cannot identify the missing player",
    );
    assert.equal(existsSync(log), false);
    writeFileSync(app, bytes);
    chmodSync(app, 0o640);
    const before = statSync(app);
    for (const meta of [
      { ...good, sha256: "0".repeat(64) },
      { ...good, sizeBytes: good.sizeBytes + 1 },
      {},
    ]) {
      const result = run(meta);
      assert.equal(result.status, 1, result.stderr);
      assert.match(result.stderr, /no files were changed/);
    }
    const result = run(good);
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /binary is not replaced/);
    assert.equal(readFileSync(app, "utf8"), bytes);
    assert.equal(statSync(app).mode, before.mode);
    assert.equal(statSync(app).ino, before.ino);
    assert.equal(statSync(app).mtimeMs, before.mtimeMs);
    assert.deepEqual(
      readFileSync(log, "utf8").trim().split("\n"),
      Array(4).fill(
        "-fsS __TILECAST_SERVER_URL__/api/v1/install/linux?sha256=" + sha,
      ),
    );
    rmSync(app);
    symlinkSync("../.config/systemd/user/tilecast-player.service", app);
    assert.equal(
      run(good).status,
      1,
      "symlink is not a trusted installed artifact",
    );
    assert.equal(readFileSync(log, "utf8").trim().split("\n").length, 4);
    assert.equal(
      readFileSync(
        join(home, ".config/systemd/user/tilecast-player.service"),
        "utf8",
      ),
      "fixture unit",
    );
    const source = readFileSync(installer, "utf8");
    assert.doesNotMatch(
      source,
      /install\/linux\/artifact|mv -f|chmod [^\n]*appimage|chown [^\n]*appimage/,
    );
  } finally {
    rmSync(root, { force: true, recursive: true });
  }
});
