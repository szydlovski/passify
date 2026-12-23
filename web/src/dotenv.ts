// Reading and writing .env text. What toDotenv writes, parseEnv reads back
// exactly; files from elsewhere are read the way dotenv tools do.

// One quoted value: the closing quote ends the line, but for a comment. It
// may span lines. Only double quotes know escapes.
const QUOTED = /^(?:"((?:\\[^]|[^"\\])*)"|'([^']*)')[ \t]*(?:#.*)?(?=\n|$)/;
const ESCAPES: Record<string, string> = { "\\": "\\", '"': '"', $: "$", n: "\n", r: "\r" };

// parseEnv reads KEY=value lines, ignoring blanks and # comments.
export function parseEnv(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  let rest = text.replace(/\r\n/g, "\n");
  while (rest) {
    const end = rest.indexOf("\n");
    const line = (end < 0 ? rest : rest.slice(0, end)).trim();
    const m = /^[ \t]*([^\s#=][^=\n]*)=/.exec(rest);
    const quoted = m && QUOTED.exec(rest.slice(m[0].length));
    let used = end < 0 ? rest.length : end + 1;
    if (m) {
      let v: string;
      if (quoted) {
        used = m[0].length + quoted[0].length + 1;
        v = quoted[2] ?? quoted[1].replace(/\\([\\"$nr])/g, (_, c: string) => ESCAPES[c]);
      } else {
        v = line.slice(line.indexOf("=") + 1);
        // Quotes inside quotes, as in "{"a":1}": only the outer ones go.
        if (/^".*"$/.test(v) || /^'.*'$/.test(v)) v = v.slice(1, -1);
      }
      out[m[1].trim().replace(/^export\s+/, "")] = v;
    }
    rest = rest.slice(used);
  }
  return out;
}

// Single quotes keep everything as it is, line breaks too. A value with a
// single quote in it, or a carriage return (text fields drop those), is
// written in double quotes with escapes.
function quote(v: string): string {
  if (v && !/[\s#"'`\\]/.test(v)) return v;
  if (!/['\r]/.test(v)) return `'${v}'`;
  return `"${v.replace(/[\\"$]/g, "\\$&").replace(/\n/g, "\\n").replace(/\r/g, "\\r")}"`;
}
export const toDotenv = (env: Record<string, string>) => Object.entries(env).map(([k, v]) => `${k}=${quote(v)}`).join("\n");
