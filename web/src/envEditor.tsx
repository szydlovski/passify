import { useEffect, useRef, useState } from "react";
import { Icon, useToast } from "./ui";
import { copyText } from "./clipboard";

// parseEnv reads KEY=value lines, ignoring blanks and # comments.
export function parseEnv(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const i = line.indexOf("=");
    if (i <= 0) continue;
    let v = line.slice(i + 1);
    if (/^".*"$/.test(v) || /^'.*'$/.test(v)) v = v.slice(1, -1);
    out[line.slice(0, i).trim().replace(/^export\s+/, "")] = v;
  }
  return out;
}

type Row = { id: number; key: string; value: string };

let nextId = 1;
const toRows = (env: Record<string, string>): Row[] => Object.entries(env).map(([key, value]) => ({ id: nextId++, key, value }));
const toEnv = (rows: Row[]) => {
  const out: Record<string, string> = {};
  for (const r of rows) if (r.key.trim()) out[r.key.trim()] = r.value;
  return out;
};
const quote = (v: string) => (/[\s#"'\\]/.test(v) || v === "" ? JSON.stringify(v) : v);
export const toDotenv = (env: Record<string, string>) => Object.entries(env).map(([k, v]) => `${k}=${quote(v)}`).join("\n");
const same = (a: Record<string, string>, b: Record<string, string>) => JSON.stringify(a) === JSON.stringify(b);
const validKey = (k: string) => /^[A-Za-z_][A-Za-z0-9_.-]*$/.test(k);

// EnvEditor edits variables as a table, one row per variable, or as a raw
// .env file. Switching modes carries the edits across; pasting a whole .env
// into a name field fills in the table.
export function EnvEditor({ value, onChange, disabled, note }: {
  value: Record<string, string>;
  onChange: (env: Record<string, string>) => void;
  disabled?: boolean;
  note?: string;
}) {
  const [mode, setMode] = useState<"table" | "raw">("table");
  const [rows, setRows] = useState<Row[]>(() => toRows(value));
  const [raw, setRaw] = useState(() => toDotenv(value));
  const [shown, setShown] = useState<Set<number>>(new Set());
  const [filter, setFilter] = useState("");
  const [editing, setEditing] = useState<number | null>(null);
  const toast = useToast();
  const focusId = useRef<number | null>(null);

  // Outside changes (reset, JSON edits, a fresh revision) replace local edits.
  useEffect(() => {
    if (!same(value, toEnv(rows))) setRows(toRows(value));
    if (mode === "raw" && !same(value, parseEnv(raw))) setRaw(toDotenv(value));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value]);

  const commit = (next: Row[]) => {
    setRows(next);
    const env = toEnv(next);
    if (!same(env, value)) onChange(env);
  };
  const update = (id: number, patch: Partial<Row>) => commit(rows.map((r) => (r.id === id ? { ...r, ...patch } : r)));
  const add = () => {
    const r = { id: nextId++, key: "", value: "" };
    focusId.current = r.id;
    setRows([...rows, r]);
    setFilter("");
  };

  const pasteInto = (id: number, e: React.ClipboardEvent<HTMLInputElement>) => {
    const text = e.clipboardData.getData("text");
    if (!text.includes("\n") || !text.includes("=")) return;
    e.preventDefault();
    const parsed = parseEnv(text);
    const n = Object.keys(parsed).length;
    if (!n) return;
    const merged = { ...toEnv(rows.filter((r) => r.id !== id)), ...parsed };
    commit(toRows(merged));
    toast({ title: `Pasted ${n} variable${n === 1 ? "" : "s"}` });
  };

  const switchTo = (m: "table" | "raw") => {
    if (m === mode) return;
    if (m === "raw") setRaw(toDotenv(toEnv(rows)));
    else commit(toRows(parseEnv(raw)));
    setMode(m);
  };

  const keys = rows.map((r) => r.key.trim());
  const dup = (k: string) => k && keys.filter((x) => x === k).length > 1;
  const visible = rows.filter((r) => !filter || r.key.toLowerCase().includes(filter.toLowerCase()));
  const count = Object.keys(value).length;

  return (
    <div className="env-editor">
      <div className="env-bar">
        <div className="seg sm" role="tablist" aria-label="Editor mode">
          <button type="button" role="tab" aria-selected={mode === "table"} className={mode === "table" ? "on" : ""} onClick={() => switchTo("table")}>Table</button>
          <button type="button" role="tab" aria-selected={mode === "raw"} className={mode === "raw" ? "on" : ""} onClick={() => switchTo("raw")}>Raw .env</button>
        </div>
        {mode === "table" && count > 6 && (
          <input className="input sm" placeholder="Filter variables" value={filter} onChange={(e) => setFilter(e.target.value)} style={{ maxWidth: 220 }} />
        )}
        <span style={{ flex: 1 }} />
        <span className="muted" style={{ fontSize: 12 }}>{count} variable{count === 1 ? "" : "s"} · stored encrypted</span>
        {count > 0 && (
          <button type="button" className="btn sm" onClick={() => copyText(toDotenv(value)).then(() => toast({ title: "Copied as .env" }))}>
            Copy .env
          </button>
        )}
      </div>

      {mode === "raw" ? (
        <>
          <textarea className="textarea mono" rows={Math.min(24, Math.max(8, raw.split("\n").length + 1))} value={raw} disabled={disabled}
            spellCheck={false} aria-label="Variables as a .env file" placeholder={"DATABASE_URL=postgres://…\n# comments are fine"}
            onChange={(e) => { setRaw(e.target.value); const env = parseEnv(e.target.value); if (!same(env, value)) onChange(env); }} />
          <small className="muted" style={{ fontSize: 12 }}>One <span className="mono">KEY=value</span> per line. Switch back to Table to check what was read.</small>
        </>
      ) : (
        <div className="env-table">
          {rows.length === 0 && (
            <div className="env-empty">
              No variables yet. Add one, or paste a whole <span className="mono">.env</span> file into a name field.
            </div>
          )}
          {visible.map((r) => {
            const k = r.key.trim();
            const bad = k && !validKey(k) ? "Names use letters, digits and _" : dup(k) ? "Defined twice: the last one wins" : "";
            const reveal = shown.has(r.id);
            return (
              <div key={r.id} className={"env-row" + (bad ? " bad" : "")}>
                <input className="input mono" value={r.key} placeholder="NAME" disabled={disabled} aria-label="Variable name"
                  autoFocus={focusId.current === r.id} spellCheck={false}
                  onChange={(e) => update(r.id, { key: e.target.value.replace(/\s/g, "_") })}
                  onPaste={(e) => pasteInto(r.id, e)} title={bad || undefined} />
                <div className="env-value">
                  <input className="input mono" type={reveal || editing === r.id || !r.value ? "text" : "password"}
                    onFocus={() => setEditing(r.id)} onBlur={() => setEditing(null)} value={r.value} placeholder="value"
                    disabled={disabled} aria-label={`Value of ${k || "variable"}`} spellCheck={false} autoComplete="off"
                    onChange={(e) => update(r.id, { value: e.target.value })} />
                  {r.value && (
                    <button type="button" className="icon-btn" aria-label={reveal ? "Hide value" : "Show value"} title={reveal ? "Hide" : "Show"}
                      onClick={() => setShown((s) => { const n = new Set(s); if (n.has(r.id)) n.delete(r.id); else n.add(r.id); return n; })}>
                      <Icon name={reveal ? "eyeOff" : "eye"} size={14} />
                    </button>
                  )}
                </div>
                <button type="button" className="icon-btn" disabled={disabled} aria-label={`Remove ${k || "variable"}`} title="Remove"
                  onClick={() => commit(rows.filter((x) => x.id !== r.id))}>
                  <Icon name="x" size={14} />
                </button>
                {bad && <div className="env-warn">{bad}</div>}
              </div>
            );
          })}
          {filter && visible.length === 0 && <div className="env-empty">No variable matches “{filter}”.</div>}
          <div>
            <button type="button" className="btn sm" disabled={disabled} onClick={add}><Icon name="plus" size={13} /> Add variable</button>
          </div>
        </div>
      )}
      {note && <small className="muted" style={{ fontSize: 12 }}>{note}</small>}
    </div>
  );
}
