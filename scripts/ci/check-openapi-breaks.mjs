import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { isMap, isSeq, LineCounter, parseDocument } from "yaml";

// This approval is for the original TeenKode fork baseline only. Remove the
// approval explicitly when the comparison base moves past this transition.
export const APPROVED_BASE = "a25fd5051847243728f172f2c63b5849edfd3617";
const PATH = "/api/v1/install/linux/artifact";
const RULE = "new-required-request-parameter";
const TEXT = "added the new required `query` request parameter `sha256`";
const PATTERN = "^[a-f0-9]{64}$";
const PIN_FIELDS = new Set(["name", "in", "required", "description", "schema"]);
const ALLOWED = new Map([
  [
    "GET",
    {
      operationId: "installableLinuxPlayerArtifact",
      fingerprint: "076f72701b5c",
    },
  ],
  [
    "HEAD",
    {
      operationId: "headInstallableLinuxPlayerArtifact",
      fingerprint: "85cabeecb4ab",
    },
  ],
]);

function reject(message) {
  throw new Error(message);
}

function parseReport(raw, status) {
  // The pinned oasdiff emits exit 1 only for --fail-on ERR after a report.
  if (status !== 0 && status !== 1)
    reject(`oasdiff invocation failed (exit ${status})`);
  let rows;
  try {
    rows = JSON.parse(raw);
  } catch {
    reject("missing or malformed oasdiff JSON report");
  }
  if (!Array.isArray(rows)) reject("oasdiff JSON report must be an array");
  // JSON.parse permits duplicate keys. An ambiguous severity or tuple is not
  // a valid report from the pinned formatter.
  if (parseDocument(raw, { schema: "json", uniqueKeys: true }).errors.length) {
    reject("malformed oasdiff JSON report");
  }
  for (const row of rows) {
    if (
      !row ||
      typeof row !== "object" ||
      Array.isArray(row) ||
      typeof row.id !== "string" ||
      !row.id ||
      typeof row.text !== "string" ||
      !row.text ||
      ![1, 2, 3].includes(row.level) ||
      typeof row.fingerprint !== "string" ||
      !/^[a-f0-9]{12}$/.test(row.fingerprint)
    ) {
      reject("malformed oasdiff finding");
    }
  }
  const errors = rows.filter((row) => row.level === 3);
  if (status !== Number(errors.length > 0))
    reject("oasdiff status and JSON findings disagree");
  return { rows, errors };
}

function spec(text) {
  const lines = new LineCounter();
  const doc = parseDocument(text, { lineCounter: lines });
  if (doc.errors.length || doc.warnings.length)
    reject("cannot read the normalized OpenAPI contract");
  const route = doc.getIn(["paths", PATH], true);
  if (!isMap(route)) reject("legacy artifact path missing from the contract");
  return { route, lines, security: doc.get("security", true) };
}

function effectiveParams({ route, security }, method, operationId) {
  const op = route.get(method.toLowerCase(), true);
  if (!isMap(op) || op.get("operationId") !== operationId) {
    reject(`missing or changed legacy ${method} operation identity`);
  }
  // The pinned breaking report does not include new authentication that it
  // classifies as informational. The two approved operations stay public.
  const effectiveSecurity = op.has("security")
    ? op.get("security", true)
    : security;
  if (
    effectiveSecurity !== undefined &&
    (!isSeq(effectiveSecurity) || effectiveSecurity.items.length)
  ) {
    reject(
      `legacy ${method} must remain public; no authentication change was approved`,
    );
  }
  const params = [
    route.get("parameters", true),
    op.get("parameters", true),
  ].flatMap((seq) => {
    if (seq === undefined) return [];
    if (
      !isSeq(seq) ||
      seq.items.some((node) => !isMap(node) || node.has("$ref"))
    ) {
      reject(`opaque or invalid legacy ${method} parameters`);
    }
    return seq.items;
  });
  return {
    op,
    named: params.filter((param) => param.get("name") === "sha256"),
  };
}

export function reviewOpenapiCompatibility({
  baseCommit,
  baseText,
  revisionText,
  revisionFile,
  reportText,
  status,
}) {
  const { rows, errors } = parseReport(reportText, status);
  if (baseCommit !== APPROVED_BASE) {
    reject(
      `stale legacy allowance: it is scoped to ${APPROVED_BASE}; review or remove it explicitly for this base`,
    );
  }

  const seen = new Set();
  for (const row of errors) {
    const expected = ALLOWED.get(row.operation);
    if (
      !expected ||
      seen.has(row.operation) ||
      row.id !== RULE ||
      row.path !== PATH ||
      row.section !== "paths" ||
      row.operationId !== expected.operationId ||
      row.fingerprint !== expected.fingerprint ||
      row.text !== TEXT
    ) {
      reject(
        "unexpected or duplicate breaking OpenAPI finding; see the unfiltered report above",
      );
    }
    seen.add(row.operation);
  }
  if (seen.size !== ALLOWED.size) {
    reject(
      "stale legacy allowance: the exact two approved errors must both be present",
    );
  }

  const before = spec(baseText);
  const after = spec(revisionText);
  for (const row of errors) {
    const method = row.operation;
    if (effectiveParams(before, method, row.operationId).named.length) {
      reject(`legacy ${method} no longer introduces a new sha256 parameter`);
    }
    const { op, named } = effectiveParams(after, method, row.operationId);
    const pin = named[0];
    const schema = pin?.get("schema", true);
    if (
      named.length !== 1 ||
      !pin.items.every(({ key }) => PIN_FIELDS.has(key?.value)) ||
      (pin.has("description") && typeof pin.get("description") !== "string") ||
      pin.get("in") !== "query" ||
      pin.get("required") !== true ||
      !isMap(schema) ||
      // oasdiff reports only the addition of this parameter. Do not let a
      // silent length, enum, composition, or serialization change ride it.
      schema.items.length !== 2 ||
      schema.get("type") !== "string" ||
      schema.get("pattern") !== PATTERN ||
      !isMap(op.get("responses", true)) ||
      !op.get("responses", true).has("400")
    ) {
      reject(
        `legacy ${method} must require one exact query.sha256 and document its 400 response`,
      );
    }

    // v1.32.1's JSON has no parameter fields. Its structured revision
    // source points into the parsed YAML at the actual parameter node.
    const position = after.lines.linePos(pin.range[0]);
    if (
      typeof row.revisionSource?.file !== "string" ||
      resolve(row.revisionSource.file) !== resolve(revisionFile) ||
      row.revisionSource.line !== position.line ||
      row.revisionSource.column !== position.col
    ) {
      reject(
        `oasdiff finding does not point to the approved ${method} query parameter`,
      );
    }
  }
  return {
    errors,
    warnings: rows.filter((row) => row.level === 2).length,
    findings: rows.length,
  };
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href
) {
  const [baseCommit, baseFile, revisionFile, reportFile, statusArg] =
    process.argv.slice(2);
  try {
    const result = reviewOpenapiCompatibility({
      baseCommit,
      revisionFile,
      baseText: readFileSync(baseFile, "utf8"),
      revisionText: readFileSync(revisionFile, "utf8"),
      reportText: readFileSync(reportFile, "utf8"),
      status: /^[0-9]+$/.test(statusArg ?? "") ? Number(statusArg) : NaN,
    });
    for (const found of result.errors) {
      console.log(
        `Approved legacy break: ${found.operation} ${found.path} now requires query.sha256 (${found.id})`,
      );
    }
    console.log(
      `OpenAPI compatibility: ${result.findings} findings reported, ${result.warnings} warnings retained, exactly two approved errors.`,
    );
  } catch (error) {
    console.error(`openapi-compat: ${error.message}`);
    process.exitCode = 1;
  }
}
