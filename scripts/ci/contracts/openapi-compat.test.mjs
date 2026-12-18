import assert from "node:assert/strict";
import { test } from "node:test";
import { LineCounter, parseDocument, stringify } from "yaml";
import {
  APPROVED_BASE,
  reviewOpenapiCompatibility,
} from "../check-openapi-breaks.mjs";

const path = "/api/v1/install/linux/artifact";
const revisionFile = "/tmp/example-normalized-revision.yaml";
const id = "new-required-request-parameter";
const text = "added the new required `query` request parameter `sha256`";
const pin = {
  name: "sha256",
  in: "query",
  required: true,
  schema: { type: "string", pattern: "^[a-f0-9]{64}$" },
};
const operations = [
  ["GET", "installableLinuxPlayerArtifact", "076f72701b5c"],
  ["HEAD", "headInstallableLinuxPlayerArtifact", "85cabeecb4ab"],
];
const artifact = Object.fromEntries(
  operations.map(([method, operationId]) => [
    method.toLowerCase(),
    {
      operationId,
      responses: {
        200: { description: "Artifact" },
        400: { description: "Bad pin" },
      },
    },
  ]),
);
const base = {
  openapi: "3.0.3",
  info: { title: "Fixture", version: "1" },
  paths: { [path]: artifact },
};

function fixture(mutate = () => {}, inherited = false) {
  const revision = structuredClone(base);
  const route = revision.paths[path];
  if (inherited) {
    route.parameters = [structuredClone(pin)];
  } else {
    for (const method of ["get", "head"])
      route[method].parameters = [structuredClone(pin)];
  }
  mutate(route);
  const revisionText = stringify(revision);
  const lines = new LineCounter();
  const doc = parseDocument(revisionText, { lineCounter: lines });
  const rows = operations.map(([operation, operationId, fingerprint]) => {
    const start =
      doc.getIn(
        [
          "paths",
          path,
          ...(inherited ? [] : [operation.toLowerCase()]),
          "parameters",
          0,
        ],
        true,
      )?.range?.[0] ?? 0;
    const { line, col } = lines.linePos(start);
    return {
      id,
      text,
      operation,
      operationId,
      fingerprint,
      path,
      level: 3,
      section: "paths",
      revisionSource: { file: revisionFile, line, column: col },
    };
  });
  rows.push({
    id: "response-property-pattern-changed",
    text: "Unrelated retained warning",
    fingerprint: "123456789abc",
    level: 2,
    path: "/api/v1/synthetic",
  });
  return {
    rows,
    settings: {
      baseCommit: APPROVED_BASE,
      baseText: stringify(base),
      revisionText,
      revisionFile,
      status: 1,
      reportText: JSON.stringify(rows),
    },
  };
}
function reviewWithRows(f, rows) {
  return reviewOpenapiCompatibility({
    ...f.settings,
    reportText: JSON.stringify(rows),
  });
}

test("accepts only the two exact errors and accounts for the unrelated warning", () => {
  const f = fixture();
  const actual = reviewWithRows(f, [...f.rows].reverse());
  assert.deepEqual(
    actual.errors.map((error) => error.operation),
    ["HEAD", "GET"],
  );
  assert.equal(actual.warnings, 1);
  assert.equal(actual.findings, 3);
});

test("checks one effective pin on both operations if inherited", () => {
  const f = fixture(() => {}, true);
  assert.equal(reviewOpenapiCompatibility(f.settings).errors.length, 2);
});

test("rejects another path, method, operation ID, rule, parameter, fingerprint or security error", () => {
  const f = fixture();
  for (const change of [
    { path: "/api/v1/install/linux" },
    { operation: "POST" },
    { operationId: "getDifferentArtifact" },
    { id: "api-security-added" },
    { section: "components" },
    { text: "added the new required `header` request parameter `sha256`" },
    { text: "added the new required `query` request parameter `channel`" },
    { fingerprint: "dddddddddddd" },
  ]) {
    assert.throws(
      () =>
        reviewWithRows(f, [{ ...f.rows[0], ...change }, ...f.rows.slice(1)]),
      /unexpected or duplicate/,
      JSON.stringify(change),
    );
  }
  assert.throws(
    () =>
      reviewWithRows(f, [
        ...f.rows,
        { ...f.rows[0], id: "api-security-added" },
      ]),
    /unexpected or duplicate/,
  );
});

test("a duplicate pair or any third error is not an allowance", () => {
  const f = fixture();
  for (const unexpected of [
    f.rows[0],
    { ...f.rows[0], id: "api-security-removed", path: "/api/v1/auth/login" },
    {
      ...f.rows[0],
      text: "added the new required `query` request parameter `channel`",
    },
  ]) {
    assert.throws(
      () => reviewWithRows(f, [...f.rows, unexpected]),
      /unexpected or duplicate/,
    );
  }
});

test("actual contract and structured source, not the supplied change description alone, must agree", () => {
  for (const mutate of [
    (route) => {
      route.get.parameters[0].required = false;
    },
    (route) => {
      route.get.parameters[0].in = "header";
    },
    (route) => {
      route.get.parameters[0].name = "channel";
    },
    (route) => {
      route.get.parameters[0].schema.pattern = ".*";
    },
    (route) => {
      delete route.get.responses[400];
    },
    (route) => {
      route.parameters = [{ ...pin, in: "cookie" }];
    },
    (route) => {
      route.parameters = [{ $ref: "#/components/parameters/opaque" }];
    },
  ]) {
    const f = fixture(mutate);
    assert.throws(
      () => reviewOpenapiCompatibility(f.settings),
      /query.sha256|opaque/,
    );
  }
  const f = fixture();
  for (const revisionSource of [
    { ...f.rows[0].revisionSource, file: "/tmp/other.yaml" },
    { ...f.rows[0].revisionSource, line: f.rows[1].revisionSource.line },
    { ...f.rows[0].revisionSource, column: 99 },
    undefined,
  ]) {
    assert.throws(
      () =>
        reviewWithRows(f, [
          { ...f.rows[0], revisionSource },
          ...f.rows.slice(1),
        ]),
      /does not point/,
    );
  }
  assert.throws(
    () =>
      reviewOpenapiCompatibility({
        ...f.settings,
        baseText: f.settings.revisionText,
      }),
    /no longer introduces/,
  );
});

test("does not admit unreported validation or serialization changes on a new pin", () => {
  for (const extra of [
    { maxLength: 32 },
    { minLength: 65 },
    { enum: ["a".repeat(64)] },
    { const: "a".repeat(64) },
    { not: { pattern: "a" } },
    { allOf: [{ maxLength: 32 }] },
    { $ref: "#/components/schemas/different" },
  ]) {
    const f = fixture((route) =>
      Object.assign(route.get.parameters[0].schema, extra),
    );
    assert.throws(
      () => reviewOpenapiCompatibility(f.settings),
      /one exact query.sha256/,
    );
  }
  for (const extra of [
    { style: "spaceDelimited" },
    { allowEmptyValue: true },
    { allowReserved: true },
    { explode: false },
    { content: { "text/plain": { schema: { type: "string" } } } },
  ]) {
    const f = fixture((route) => Object.assign(route.get.parameters[0], extra));
    assert.throws(
      () => reviewOpenapiCompatibility(f.settings),
      /one exact query.sha256/,
    );
  }
  const f = fixture((route) => {
    route.get.parameters[0].description = "Operator-verified bytes";
  });
  assert.equal(reviewOpenapiCompatibility(f.settings).errors.length, 2);
});

test("an informational authentication change on the allowed operations still fails", () => {
  const direct = fixture((route) => {
    route.head.security = [{ fixtureBearer: [] }];
  });
  assert.throws(
    () => reviewOpenapiCompatibility(direct.settings),
    /must remain public/,
  );
  const inherited = fixture();
  assert.throws(
    () =>
      reviewOpenapiCompatibility({
        ...inherited.settings,
        revisionText:
          inherited.settings.revisionText +
          "security:\n  - fixtureBearer: []\n",
      }),
    /must remain public/,
  );
});

test("stale allowances cannot pass with one missing error or a clean future base", () => {
  const f = fixture();
  assert.throws(() => reviewWithRows(f, f.rows.slice(1)), /both be present/);
  assert.throws(
    () =>
      reviewOpenapiCompatibility({
        ...f.settings,
        reportText: "[]",
        status: 0,
      }),
    /both be present/,
  );
  assert.throws(
    () =>
      reviewOpenapiCompatibility({
        ...f.settings,
        baseCommit: "f".repeat(40),
        baseText: f.settings.revisionText,
        reportText: "[]",
        status: 0,
      }),
    /scoped to/,
  );
  assert.throws(
    () =>
      reviewOpenapiCompatibility({
        ...f.settings,
        baseCommit: "f".repeat(40),
      }),
    /scoped to/,
  );
});

test("malformed reports, severities, duplicate keys, and invocation errors fail closed", () => {
  const f = fixture();
  for (const raw of [
    "",
    "null",
    "{}",
    f.settings.reportText.slice(0, -1),
    f.settings.reportText + "\nerror after report",
    f.settings.reportText.replace('"level":3', '"level":2,"level":3'),
  ]) {
    assert.throws(
      () => reviewOpenapiCompatibility({ ...f.settings, reportText: raw }),
      /malformed|must be an array/,
    );
  }
  for (const level of [0, 4, "3", null]) {
    assert.throws(
      () => reviewWithRows(f, [{ ...f.rows[0], level }, ...f.rows.slice(1)]),
      /malformed/,
    );
  }
  for (const status of [2, 7, 100, 126, 137]) {
    assert.throws(
      () => reviewOpenapiCompatibility({ ...f.settings, status }),
      /invocation failed/,
    );
  }
  assert.throws(
    () => reviewOpenapiCompatibility({ ...f.settings, status: 0 }),
    /disagree/,
  );
  assert.throws(
    () =>
      reviewOpenapiCompatibility({
        ...f.settings,
        reportText: JSON.stringify(f.rows.slice(2)),
      }),
    /disagree/,
  );
});
