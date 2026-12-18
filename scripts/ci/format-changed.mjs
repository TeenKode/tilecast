import { execFileSync } from "node:child_process";
import { lstatSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

export function changedFiles(baseSha, cwd = process.cwd()) {
  const output = execFileSync(
    "git",
    [
      "diff",
      "--find-renames",
      "--name-only",
      "-z",
      "--diff-filter=ACMR",
      baseSha,
      "HEAD",
      "--",
    ],
    { cwd, encoding: "utf8" },
  );
  // Prettier refuses a symbolic link given by name. The file it points to is
  // checked where it lives.
  return output
    .split("\0")
    .filter(Boolean)
    .filter((file) => !lstatSync(join(cwd, file)).isSymbolicLink());
}

// npx wraps the command in a single shell argument; a real full fork diff
// exceeded 219 KB before Prettier even started. Pass path arguments to the
// installed CLI directly, in bounded batches, without dropping any path.
export const FORMAT_PATH_BYTES = 16 * 1024;

export function formatBatches(files, limit = FORMAT_PATH_BYTES) {
  const batches = [];
  let batch = [];
  let bytes = 0;
  for (const file of files) {
    const arg = `./${file}`;
    const size = Buffer.byteLength(arg) + 1;
    if (batch.length > 0 && bytes + size > limit) {
      batches.push(batch);
      batch = [];
      bytes = 0;
    }
    batch.push(arg);
    bytes += size;
  }
  if (batch.length > 0) batches.push(batch);
  return batches;
}

export function main() {
  const baseSha = process.env.FORMAT_BASE_SHA;
  if (!baseSha) {
    throw new Error(
      "FORMAT_BASE_SHA must identify the pull request base commit",
    );
  }

  const files = changedFiles(baseSha);
  if (files.length === 0) {
    console.log("No changed files to format-check.");
    return;
  }

  const prettier = join(
    process.cwd(),
    "node_modules",
    "prettier",
    "bin",
    "prettier.cjs",
  );
  for (const batch of formatBatches(files)) {
    execFileSync(
      process.execPath,
      [prettier, "--check", "--ignore-unknown", "--", ...batch],
      { stdio: "inherit" },
    );
  }
}

if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  main();
}
