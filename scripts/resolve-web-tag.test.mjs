import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { dirname, resolve } from "node:path";

const script = resolve(dirname(fileURLToPath(import.meta.url)), "resolve-web-tag.mjs");

function makeRoot(version) {
  const root = mkdtempSync(join(tmpdir(), "resolve-web-tag-"));
  mkdirSync(join(root, ".github", "versions"), { recursive: true });
  writeFileSync(
    join(root, ".github", "versions", "server.yaml"),
    `# server version\nversion: "${version}"\nnotes: |\n  release notes\n`,
  );
  return root;
}

test("derives web tag from declared server version", () => {
  const root = makeRoot("1.5.0-rc.1");
  const out = execFileSync("node", [script, root], { encoding: "utf8" }).trim();
  assert.equal(out, "gospeak-web-v1.5.0-rc.1");
});

test("handles single-quoted and unquoted version", () => {
  const root = makeRoot("2.0.0");
  const out = execFileSync("node", [script, root], { encoding: "utf8" }).trim();
  assert.equal(out, "gospeak-web-v2.0.0");
});

test("fails when version missing", () => {
  const root = mkdtempSync(join(tmpdir(), "resolve-web-tag-"));
  mkdirSync(join(root, ".github", "versions"), { recursive: true });
  writeFileSync(join(root, ".github", "versions", "server.yaml"), "# no version\nnotes: |\n  x\n");
  assert.throws(() => execFileSync("node", [script, root], { encoding: "utf8", stdio: "pipe" }));
});
