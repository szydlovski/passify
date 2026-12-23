import assert from "node:assert/strict";
import { test } from "node:test";
import { applyEdits, editsOf, overwritten } from "../src/edits.ts";

test("edits stay on top of what someone else saves meanwhile", () => {
  const before = { A: "1", B: "1", D: "1" };
  const edits = editsOf(before, { A: "2", B: "1", N: "new" }); // A changed, D removed, N added
  const now = { A: "1", B: "theirs", C: "theirs", D: "1" };
  assert.deepEqual(applyEdits(now, edits), { A: "2", B: "theirs", C: "theirs", N: "new" });
  assert.deepEqual(overwritten(now, edits), []);
});

test("a value both changed is noticed, also after typing on", () => {
  const edits = editsOf({ A: "1" }, { A: "2" });
  assert.deepEqual(overwritten({ A: "theirs" }, edits), ["A"]);
  assert.deepEqual(overwritten({ A: "theirs" }, editsOf({ A: "theirs" }, { A: "23" }, edits)), ["A"]);
  assert.deepEqual(overwritten({ A: "2" }, edits), []);
});

test("an edit taken back is no edit", () => {
  assert.deepEqual(editsOf({ A: "1" }, { A: "1" }, { A: { from: "1", to: "2" } }), {});
});
