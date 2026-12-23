// The places backups are copied to: picking them, how long copies stay in
// each, and whether each has its copy.
import "./backupTargets.css";
import { useState } from "react";
import { Link } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { api, type BackupItem, type BackupRun, type Backups, type BackupTarget, type TargetInput } from "./api";
import { ago, describeError, Icon, useToast } from "./ui";
import { useStorage } from "./storage";

export const targetInputs = (ts: BackupTarget[]): TargetInput[] =>
  ts.map((t) => ({ storage: t.storage.id, keepDays: t.keepDays, keepWeeks: t.keepWeeks, keepMonths: t.keepMonths }));

export const sameTargets = (a: TargetInput[], b: TargetInput[]) => JSON.stringify(a) === JSON.stringify(b);

const NEW: Omit<TargetInput, "storage"> = { keepDays: 14, keepWeeks: 0, keepMonths: 0 };

function Keep({ label, value, min, max, onChange }: { label: string; value: number; min: number; max: number; onChange: (n: number) => void }) {
  const [text, setText] = useState<string | null>(null); // while typing
  const fit = (s: string) => Math.min(max, Math.max(min, Math.round(+s) || min));
  return (
    <label style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
      <input className="input" type="number" min={min} max={max} value={text ?? value}
        onChange={(e) => { setText(e.target.value); if (e.target.value !== "") onChange(fit(e.target.value)); }} onBlur={() => setText(null)} /> {label}
    </label>
  );
}

// TargetsEditor edits an ordered list of places; the first is the one
// restores read.
export function TargetsEditor({ value, onChange, empty }: { value: TargetInput[]; onChange: (v: TargetInput[]) => void; empty: string }) {
  const st = useStorage();
  const all = st.data?.locations ?? [];
  const left = all.filter((l) => !value.some((t) => t.storage === l.id));
  const set = (i: number, change: Partial<TargetInput>) => onChange(value.map((t, j) => (j === i ? { ...t, ...change } : t)));
  const first = (i: number) => onChange([value[i], ...value.filter((_, j) => j !== i)]);
  return (
    <div className="places">
      {value.map((t, i) => {
        const name = all.find((l) => l.id === t.storage)?.name ?? "Unknown place";
        return (
          <div key={t.storage} className="place">
            <div className="place-top">
              <b>{name}</b>
              {i === 0 && value.length > 1 && <span className="pill idle" title="Restores read this copy first">First</span>}
              <span className="end">
                {i > 0 && <button type="button" className="btn sm" onClick={() => first(i)}>Make first</button>}
                <button type="button" className="icon-btn" aria-label={`Remove ${name}`} title="Stop copying here. Copies already there stay." onClick={() => onChange(value.filter((_, j) => j !== i))}><Icon name="close" size={14} /></button>
              </span>
            </div>
            <div className="place-keep">
              <span className="muted">Keep</span>
              <Keep label="Days" min={1} max={3650} value={t.keepDays} onChange={(keepDays) => set(i, { keepDays })} />
              <Keep label="Weeks" min={0} max={520} value={t.keepWeeks} onChange={(keepWeeks) => set(i, { keepWeeks })} />
              <Keep label="Months" min={0} max={120} value={t.keepMonths} onChange={(keepMonths) => set(i, { keepMonths })} />
            </div>
          </div>
        );
      })}
      {value.length === 0 && <div className="muted" style={{ fontSize: 13 }}>{empty}</div>}
      {left.length > 0 ? (
        <select className="input" style={{ maxWidth: 280 }} aria-label="Add a place" value="" onChange={(e) => e.target.value && onChange([...value, { storage: e.target.value, ...NEW }])}>
          <option value="">{value.length ? "Copy to another place…" : "Copy to…"}</option>
          {left.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
        </select>
      ) : st.data && all.length === 0 ? (
        <div className="muted" style={{ fontSize: 13 }}>No storage yet. <Link to="/settings/backups">Add a location</Link></div>
      ) : null}
      {value.some((t) => t.keepWeeks + t.keepMonths > 0) && (
        <div className="faint" style={{ fontSize: 12 }}>Every backup of the last days stays, then the last one of each week and month.</div>
      )}
    </div>
  );
}

// ofService is a run as one service sees it: another's trouble is not its own.
export function ofService(r: BackupRun, serviceId: string): BackupRun {
  const items = r.items.filter((it) => it.serviceId === serviceId);
  if (r.state === "running" || !items.length) return { ...r, items };
  const failed = items.find((it) => it.error && !it.error.endsWith("not backed up"));
  const missing = items.flatMap((it) => it.copies ?? []).find((c) => !c.ok);
  if (failed) return { ...r, items, state: "failed", error: failed.error };
  if (missing) return { ...r, items, state: r.state === "copying" ? "copying" : "partial", error: missing.error };
  return { ...r, items, state: "succeeded", error: undefined };
}

type Mark = { name: string; state: "ok" | "bad" | "wait"; why?: string };

function marksOf(r: BackupRun): Mark[] {
  const made = r.items.filter((it) => it.verified && !it.error);
  const out: Mark[] = [];
  if (made.some((it) => it.local)) out.push({ name: "This server", state: "ok" });
  const names = new Map<string, string>();
  made.forEach((it) => it.copies?.forEach((c) => names.set(c.storage, c.name || "Removed place")));
  for (const [id, name] of names) {
    const cs = made.flatMap((it) => it.copies?.filter((c) => c.storage === id) ?? []);
    const missing = cs.filter((c) => !c.ok);
    if (!missing.length) out.push({ name, state: "ok", why: cs.some((c) => c.assumed) ? "Sent before 2.0; the next restore drill checks it" : "Stored" });
    else out.push({ name, state: r.state === "running" || r.state === "copying" && !missing.some((c) => c.error) ? "wait" : "bad", why: missing.find((c) => c.error)?.error ?? "Not sent yet" });
  }
  return out;
}

const SIGN = { ok: "✓", bad: "✕", wait: "…" };

// Places marks where a run's files are.
export function Places({ r }: { r: BackupRun }) {
  const ms = marksOf(r);
  if (!ms.length) return <span className="faint">{r.state === "running" ? "" : "Gone"}</span>;
  return (
    <div className="marks">
      {ms.map((m) => (
        <span key={m.name} className={`mark ${m.state}`} title={m.why}>
          <i aria-label={m.state === "ok" ? "Stored" : m.state === "bad" ? "Missing" : "Sending"}>{SIGN[m.state]}</i>{m.name}
        </span>
      ))}
    </div>
  );
}

// failingTargets lists the places in use that take no copies now.
export function failingTargets(info: Backups): BackupTarget[] {
  const all = [...info.system.targets, ...info.apps.targets, ...info.apps.services.flatMap((s) => (s.policy ? s.targets : []))];
  const seen = new Set<string>();
  return all.filter((t) => t.status?.failingSince && !seen.has(t.storage.id) && seen.add(t.storage.id));
}

export function TargetProblems({ info }: { info: Backups }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [busy, setBusy] = useState("");
  const retry = async (t: BackupTarget) => {
    setBusy(t.storage.id);
    try {
      await api.retryCopies(t.storage.id);
      toast({ title: `Trying ${t.storage.name} again` });
      await new Promise((r) => setTimeout(r, 2000));
      await qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy("");
    }
  };
  return (
    <>
      {failingTargets(info).map((t) => (
        <div key={t.storage.id} className="error-box" style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
          <div style={{ flex: "1 1 260px", minWidth: 0, overflowWrap: "anywhere" }}>
            <b>{t.storage.name} takes no copies</b> since {ago(t.status!.failingSince)}
            <div>{describeError(new Error(t.status!.error)).title}</div>
            <div style={{ fontSize: 12 }}>New backups are still made. Missing copies are sent when it's back.</div>
          </div>
          <button type="button" className="btn sm ro-hide" disabled={!!busy} onClick={() => retry(t)}>{busy === t.storage.id ? <><span className="spinner" /> Trying…</> : "Try now"}</button>
        </div>
      ))}
    </>
  );
}

// RestoreFrom picks which copy a restore reads.
export function RestoreFrom({ item, value, onChange }: { item: BackupItem; value: string; onChange: (v: string) => void }) {
  const copies = item.copies?.filter((c) => c.ok) ?? [];
  if (copies.length + (item.local ? 1 : 0) < 2) return null;
  return (
    <label className="field"><span>From</span>
      <select className="input" value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Any good copy</option>
        {item.local && <option value="local">This server</option>}
        {copies.map((c) => <option key={c.storage} value={c.storage}>{c.name}</option>)}
      </select>
    </label>
  );
}
