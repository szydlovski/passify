import assert from "node:assert/strict";
import { test } from "node:test";
import { parseEnv, toDotenv } from "../src/dotenv.ts";

const pem = "-----BEGIN KEY-----\nab/c+d==\n-----END KEY-----\n";

test("every value survives being written and read again", () => {
  const env = {
    PLAIN: "abc", EMPTY: "", REFERENCE: "${{db.url}}", URL: "postgres://u:p@h:5432/d?a=b", HASH: "a #b", PATH_: "C:\\new\\table",
    QUOTES: 'pa"ss\\w', SINGLE: "it's", BOTH: `a'b"c\\n$HOME`, PEM: pem, CRLF: "a\r\nb", CRLF_QUOTE: "a'\r\n\"b\\", SPACES: "  a  ", TAB: "\ta",
    JSON: '{"a":"b\\n"}', QUOTED: '"abc"', SINGLE_QUOTED: "'abc'", TICK: "`a`", END: "a\\", COMMENT: "# no", LINES: "\n\nA=1\n", APOSTROPHES: "'\n'\nB=2",
  };
  assert.deepEqual(parseEnv(toDotenv(env)), env);
  for (const [k, v] of Object.entries(env)) assert.deepEqual(parseEnv(toDotenv({ [k]: v })), { [k]: v });
  // Through a text field, which turns every line break into \n.
  assert.deepEqual(parseEnv(toDotenv(env).replace(/\r\n?/g, "\n")), env);

  const parts = ["'", '"', "\\", "\n", "\r", "$", "n", "#", " ", "=", "`"];
  for (const a of parts) for (const b of parts) for (const c of parts) for (const d of parts) {
    const both = { A: a + b + c + d, B: d + c };
    assert.deepEqual(parseEnv(toDotenv(both)), both);
  }
});

test("an ordinary .env keeps its meaning", () => {
  const text = [
    "# comment", "", "export A=1", "  B = x", "URL=https://a.b/?c=d#e", "DOUBLE=\"two words\"", "ONE='it is \\n raw'", 'WINDOWS="C:\\dir"',
    'INNER="{"a":1}"', "HALF=\"abc", "TIS='tis", "NEXT='x'", 'NOTE="v" # why', "not a variable", 'KEY="line 1\\nline 2"', `PEM="${pem}"`, "LAST=z",
  ].join("\r\n");
  assert.deepEqual(parseEnv(text), {
    A: "1", B: " x", URL: "https://a.b/?c=d#e", DOUBLE: "two words", ONE: "it is \\n raw", WINDOWS: "C:\\dir",
    INNER: '{"a":1}', HALF: '"abc', TIS: "'tis", NEXT: "x", NOTE: "v", KEY: "line 1\nline 2", PEM: pem, LAST: "z",
  });
});

test("what passify env pull writes is read back", () => {
  assert.deepEqual(parseEnv('A="a\\"b\\\\c\\$d\\ne"\nB=x\n'), { A: 'a"b\\c$d\ne', B: "x" });
});
