import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Domain, type Service } from "./api";
import { describeError, Help, useConfirm, useReadOnly, useToast } from "./ui";
import "./domainOptions.css";

// What a domain does besides routing: redirect, who gets in, response
// headers and the uptime check. All of it is off until it is turned on here.

const guardFields = ["access", "allow", "open"] as const;

// applyOptions changes row i. A host has one protection, so who gets in
// changes on every row with the same host.
export function applyOptions<T extends Domain>(rows: T[], i: number, patch: Partial<Domain>): T[] {
  const guard = Object.fromEntries(Object.entries(patch).filter(([k]) => (guardFields as readonly string[]).includes(k)));
  const host = rows[i].host.trim().toLowerCase();
  return rows.map((d, j) => (j === i ? { ...d, ...patch } : host && !d.redirect && d.host.trim().toLowerCase() === host ? { ...d, ...guard } : d));
}

const registrable = (h: string) => {
  const l = h.split(".");
  return l.length === 2 || (l.length === 3 && l[1].length <= 3 && l[2].length === 2); // acme.com, acme.co.uk
};

// twinOf is the address people also type: www.acme.com for acme.com and
// the other way round.
export function twinOf(host: string): string {
  if (host.endsWith(".localhost") || !/^[a-z0-9.-]+\.[a-z]{2,}$/.test(host)) return "";
  if (host.startsWith("www.")) return host.slice(4);
  return registrable(host) ? `www.${host}` : "";
}

export function summary(d: Domain): string[] {
  const out: string[] = [];
  if (d.access === "password") out.push("Password");
  if (d.access === "signin") out.push("Passify sign-in");
  if (d.allow?.length) out.push(`${d.allow.length} allowed address${d.allow.length === 1 ? "" : "es"}`);
  if (d.uptime) out.push("Uptime check");
  const headers = Object.keys(d.headers ?? {}).length;
  if (headers) out.push(`${headers} header${headers === 1 ? "" : "s"}`);
  if (d.strictHttps) out.push("Strict HTTPS");
  return out;
}

// Lines edits a list as text, one entry per line, without fighting the
// person typing: the text is only replaced when the value changes elsewhere.
function Lines({ label, value, onChange, placeholder, split = /[\n,]/, norm = (v) => v }: {
  label: string; value: string[]; onChange: (v: string[]) => void; placeholder: string; split?: RegExp; norm?: (v: string[]) => string[];
}) {
  const parse = (t: string) => t.split(split).map((x) => x.trim()).filter(Boolean);
  const [text, setText] = useState(value.join("\n"));
  const same = norm(parse(text)).join("\n") === value.join("\n");
  useEffect(() => { if (!same) setText(value.join("\n")); }, [value.join("\n")]);
  return (
    <label className="field" style={{ flex: "1 1 240px" }}><span>{label}</span>
      <textarea className="textarea mono" rows={2} value={text} placeholder={placeholder} spellCheck={false}
        onChange={(ev) => { setText(ev.target.value); onChange(parse(ev.target.value)); }} /></label>
  );
}

const toLines = (h?: Record<string, string>) => Object.entries(h ?? {}).map(([k, v]) => `${k}: ${v}`);
const fromLines = (ls: string[]) => Object.fromEntries(ls.map((l) => {
  const i = l.indexOf(":");
  return i < 0 ? [l, ""] : [l.slice(0, i).trim(), l.slice(i + 1).trim()];
}));

export function RedirectField({ d, set }: { d: Domain; set: (p: Partial<Domain>) => void }) {
  const r = d.redirect!;
  return (
    <label className="field" style={{ flex: "2 1 200px" }}><span>Redirect to</span>
      <input className="input" value={r.to} placeholder="example.com" onChange={(ev) => set({ redirect: { ...r, to: ev.target.value.trim() } })} /></label>
  );
}

export function RedirectPermanent({ d, set }: { d: Domain; set: (p: Partial<Domain>) => void }) {
  const r = d.redirect!;
  return (
    <label className="check" title="Browsers and search engines remember a permanent redirect, so turn it on once you're sure.">
      <input type="checkbox" checked={!!r.permanent} onChange={(ev) => set({ redirect: { ...r, permanent: ev.target.checked || undefined } })} /> Permanent redirect
    </label>
  );
}

export function DomainOptions({ d, set, tls }: { d: Domain; set: (p: Partial<Domain>) => void; tls: boolean }) {
  const [open, setOpen] = useState(false);
  const on = summary(d);
  const guarded = d.access === "password" || d.access === "signin" || !!d.allow?.length;
  if (d.redirect) return null;
  return (
    // A summary still opens where the form is read-only.
    <details className="dom-details" open={open} onToggle={(ev) => setOpen(ev.currentTarget.open)}>
      <summary className="dom-actions">
        <span className="btn sm">{open ? "Hide options" : "Options"}</span>
        {!open && on.map((x) => <span key={x} className="pill idle">{x}</span>)}
        {!open && !on.length && <span className="faint" style={{ fontSize: 12 }}>Protection, uptime check, headers</span>}
      </summary>
      {open && (
        <div className="dom-opts">
          <div className="dom-opt-group">
            <div className="dom-opt-title">Who Gets In <Help>
              {d.host ? "The service's platform address gets the same protection, so it isn't a way around." : "This address follows the strictest of the service's domains unless you choose here."} Nobody gets in while Passify can't check them.
            </Help></div>
            <div className="row">
              <label className="field" style={{ flex: "0 1 220px" }}><span>Access</span>
                <select className="select" value={d.access ?? ""} onChange={(ev) => set({ access: (ev.target.value || undefined) as Domain["access"], ...(ev.target.value || d.allow?.length ? {} : { open: undefined }) })}>
                  <option value="">{d.host ? "Everyone" : "Same as the other domains"}</option>
                  {!d.host && <option value="public">Everyone</option>}
                  {d.host && d.access === "public" && <option value="public">Everyone (set in the file)</option>}
                  <option value="password">Password</option>
                  <option value="signin">Passify sign-in</option>
                </select></label>
              {d.access === "password" && <span className="muted" style={{ fontSize: 13, paddingBottom: 10 }}>The password is set below.</span>}
            </div>
            <div className="row" style={{ alignItems: "flex-start" }}>
              <Lines label="Only From These Addresses" value={d.allow ?? []} placeholder={"203.0.113.7\n198.51.100.0/24"} onChange={(v) => set({ allow: v.length ? v : undefined, ...(v.length || d.access === "password" || d.access === "signin" ? {} : { open: undefined }) })} />
              {guarded && <Lines label="Paths Open to Everyone" value={d.open ?? []} placeholder="/api/webhooks" onChange={(v) => set({ open: v.length ? v : undefined })} />}
            </div>
          </div>
          <div className="dom-opt-group">
            <label className="check"><input type="checkbox" checked={!!d.uptime} onChange={(ev) => set({ uptime: ev.target.checked ? {} : undefined })} /> Check Uptime Every Minute
              <Help>Passify asks for the page through its own proxy and alerts after three failed checks, and again when it's back. DNS and the network outside this server aren't covered.</Help></label>
            {d.uptime && (
              <div className="row">
                <label className="field" style={{ flex: "2 1 180px" }}><span>Path</span>
                  <input className="input mono" value={d.uptime.path ?? ""} placeholder={d.paths?.[0] ?? "/"} onChange={(ev) => set({ uptime: { ...d.uptime, path: ev.target.value.trim() || undefined } })} /></label>
                <label className="field" style={{ flex: "1 1 150px" }}><span>Expected Status</span>
                  <input className="input mono" inputMode="numeric" value={d.uptime.status || ""} placeholder="any below 400" onChange={(ev) => set({ uptime: { ...d.uptime, status: Number(ev.target.value.replace(/\D/g, "")) || undefined } })} /></label>
              </div>
            )}
          </div>
          <div className="dom-opt-group">
            <div className="row"><Lines label="Response Headers" value={toLines(d.headers)} placeholder="X-Robots-Tag: noindex" split={/\n/} norm={(v) => toLines(fromLines(v))} onChange={(v) => set({ headers: v.length ? fromLines(v) : undefined })} /></div>
            {tls && <label className="check"><input type="checkbox" checked={!!d.strictHttps} onChange={(ev) => set({ strictHttps: ev.target.checked || undefined })} /> Strict HTTPS
              <Help>Browsers then use only HTTPS on this address for a year, even if you turn HTTPS off here later.</Help></label>}
          </div>
        </div>
      )}
    </details>
  );
}

// AccessCard sets the one password of a service's protected domains. It is
// saved on its own, never in the service's settings, so it stays editable
// where those follow a passify.json.
export function AccessCard({ s, domains }: { s: Service; domains: Domain[] }) {
  const asked = domains.some((d) => d.access === "password");
  const has = useQuery({ queryKey: ["access", s.id], queryFn: () => api.access(s.id) }).data?.passwordSet;
  if (!asked && !has) return null;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">Visitor Password</div>
        <span className={"pill " + (has ? "ok" : "warn")}>{has ? "set" : "nobody gets in yet"}</span>
      </div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}><AccessPassword s={s} asked={asked} /></div>
    </div>
  );
}

function AccessPassword({ s, asked }: { s: Service; asked: boolean }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const readOnly = useReadOnly();
  const q = useQuery({ queryKey: ["access", s.id], queryFn: () => api.access(s.id) });
  const [pw, setPw] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const has = q.data?.passwordSet;
  const save = async () => {
    setBusy(true);
    setErr("");
    try {
      qc.setQueryData(["access", s.id], await api.setAccess(s.id, pw));
      setPw("");
      toast({ title: has ? "Password changed. Everyone signs in again." : "Password saved" });
    } catch (e) {
      setErr(describeError(e).title);
    }
    setBusy(false);
  };
  if (!q.data) return q.error ? <span className="bad-text">{describeError(q.error).title}</span> : <span className="spinner" />;
  if (readOnly) return <span className="muted" style={{ fontSize: 13 }}>{has ? "Password set" : "No password yet, so nobody gets in"}</span>;
  return (
    <>
      <label className="field" style={{ flex: "1 1 200px" }}><span>{has ? "New Password" : "Password"}</span>
        <input className="input" type="password" autoComplete="new-password" value={pw} placeholder={has ? "unchanged" : "8 characters or more"}
          onChange={(ev) => setPw(ev.target.value)} onKeyDown={(ev) => { if (ev.key === "Enter" && pw.length >= 8 && !busy) { ev.preventDefault(); save(); } }} /></label>
      <button type="button" className="btn" disabled={pw.length < 8 || busy} onClick={save}>{busy ? "Saving…" : has ? "Change" : "Set Password"}</button>
      {has && <button type="button" className="btn" disabled={busy} onClick={() => ask({
        title: "Remove the password?", confirmLabel: "Remove", busyLabel: "Removing", body: <>Domains of {s.name} that ask for it let nobody in until you set a new one.</>,
        run: async () => { qc.setQueryData(["access", s.id], await api.setAccess(s.id, "")); },
      })}>Remove</button>}
      <small className={err ? "bad-text" : "faint"} style={{ flexBasis: "100%", fontSize: 12 }}>
        {err || (asked ? "One for all of this service's domains that ask for a password. Saved right away; a new one signs everyone out." : "No domain asks for it now.")}
      </small>
    </>
  );
}
