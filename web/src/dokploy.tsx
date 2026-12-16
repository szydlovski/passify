import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type DokployItem } from "./api";
import { describeError, OpProgress, Sheet, useConfirm, useOperation, useToast } from "./ui";

const KIND: Record<DokployItem["kind"], string> = { app: "App", database: "Database", compose: "Stack" };

// DokployCard moves what Dokploy runs on this server over to Passify, one
// service at a time. It only shows where there is a Dokploy.
export function DokployCard() {
  const q = useQuery({ queryKey: ["dokploy"], queryFn: api.dokploy, retry: false, refetchInterval: 10_000 });
  const [importing, setImporting] = useState<DokployItem | null>(null);
  const items = q.data?.items ?? [];
  if (items.length === 0) return null;
  const moved = items.filter((x) => x.state === "passify").length;
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">Move from Dokploy</div>
        <span className="muted" style={{ fontSize: 13 }}>{moved} of {items.length} run here</span>
      </div>
      <div style={{ fontSize: 14, lineHeight: 1.6, color: "var(--text-2)" }}>
        Import a service first: that copies its settings and changes nothing that runs. Taking it over then runs it here with the same image and data, and you can give it back at any time. Dokploy's Traefik keeps serving the domains until you hand ports 80 and 443 to Passify.
      </div>
      {items.map((x) => <ItemRow key={x.name} item={x} onImport={() => setImporting(x)} />)}
      {importing && <ImportSheet item={importing} onClose={() => setImporting(null)} />}
    </div>
  );
}

function ItemRow({ item: x, onImport }: { item: DokployItem; onImport: () => void }) {
  const qc = useQueryClient();
  const ask = useConfirm();
  const [opId, setOpId] = useState<string>();
  const op = useOperation(opId).data;
  const busy = op?.state === "queued" || op?.state === "running";
  const start = async (back: boolean) => {
    await ask({
      title: back ? `Give ${x.service} back to Dokploy?` : `Take over ${x.name}?`,
      confirmLabel: back ? "Give back" : "Take over", busyLabel: "Starting",
      body: <>
        {back ? <p>Dokploy runs it again, with the version and settings it had there. {x.restart ? "It is down for a few seconds." : "It keeps answering meanwhile."}</p>
          : <p>Passify runs it as {x.service}. {x.restart ? "It is down for a few seconds, because two programs must not write to the same data." : "It keeps answering while it moves."} If it doesn't start here, Dokploy runs it again.</p>}
        {!back && <Notes item={x} />}
      </>,
      run: async () => {
        const started = await (back ? api.dokployGiveBack(x.name) : api.dokployTakeOver(x.name));
        setOpId(started.id);
        await qc.invalidateQueries({ queryKey: ["dokploy"] });
      },
    });
  };
  const where = x.state === "passify" ? "Runs here" : x.running ? "Runs in Dokploy" : "Stopped";
  return (
    <div className="op-row">
      <div className="top" style={{ alignItems: "center", flexWrap: "wrap" }}>
        <span className="mono" style={{ fontWeight: 600, overflowWrap: "anywhere" }}>{x.name}</span>
        <span className="muted" style={{ flex: 1, minWidth: 160 }}>
          {KIND[x.kind] ?? x.kind} · {where}
          {x.service && <> · <Link to={`/p/${x.service.split(".").join("/")}`}>{x.service}</Link></>}
        </span>
        {x.state === "dokploy" && !x.blocked && <button type="button" className="btn sm" onClick={onImport}>Import…</button>}
        {x.state === "imported" && <button type="button" className="btn sm primary" disabled={busy || !x.running} title={x.running ? undefined : "Start it in Dokploy first"} onClick={() => start(false)}>Take over…</button>}
        {x.state === "passify" && <button type="button" className="btn sm" disabled={busy} onClick={() => start(true)}>Give back…</button>}
      </div>
      {!!x.domains?.length && <div className="meta">{x.domains.join(" · ")}</div>}
      {x.blocked && <div className="muted" style={{ fontSize: 13 }}>Can't be imported: {x.blocked}.</div>}
      {x.state === "passify" && x.warnings?.map((w) => <div className="error-box" key={w}>{w}</div>)}
      {op && <OpProgress op={op} />}
    </div>
  );
}

function Notes({ item }: { item: DokployItem }) {
  if (!item.warnings?.length) return null;
  return <ul style={{ margin: "8px 0 0", paddingLeft: 18, fontSize: 13, lineHeight: 1.6 }}>{item.warnings.map((w) => <li key={w}>{w}</li>)}</ul>;
}

function ImportSheet({ item, onClose }: { item: DokployItem; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const [project, setProject] = useState("");
  const [environment, setEnvironment] = useState("production");
  const [name, setName] = useState(item.suggested);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const save = async () => {
    setBusy(true);
    setErr(null);
    try {
      await api.dokployImport(item.name, { project: project.trim(), environment: environment.trim(), name: name.trim() });
      await Promise.all([qc.invalidateQueries({ queryKey: ["dokploy"] }), qc.invalidateQueries({ queryKey: ["projects"] })]);
      toast({ title: `Imported ${item.name}`, body: "Dokploy still runs it. Take it over when you're ready." });
      onClose();
    } catch (e) {
      setErr(describeError(e));
      setBusy(false);
    }
  };
  return (
    <Sheet title={`Import ${item.name}`} onClose={onClose} footer={
      <button type="button" className="btn primary" disabled={busy || !project.trim() || !environment.trim() || !name.trim()} onClick={save}>
        {busy ? <><span className="spinner" /> Importing…</> : "Import"}
      </button>
    }>
      <label className="field"><span>Project</span>
        <input className="input mono" list="dokploy-projects" value={project} onChange={(e) => setProject(e.target.value)} placeholder="acme" />
        <small>Pick one or type a new name; a project or environment that doesn't exist is created.</small></label>
      <datalist id="dokploy-projects">{projects.data?.map((p) => <option key={p.id} value={p.name} />)}</datalist>
      <label className="field"><span>Environment</span>
        <input className="input mono" value={environment} onChange={(e) => setEnvironment(e.target.value)} /></label>
      <label className="field"><span>Service name</span>
        <input className="input mono" value={name} onChange={(e) => setName(e.target.value)} />
        <small>Other services keep reaching it as <span className="mono">{item.name}</span> too.</small></label>
      {!!item.databases?.length && <div className="muted" style={{ fontSize: 13 }}>Databases: {item.databases.join(", ")}</div>}
      {!!item.warnings?.length && <div style={{ marginTop: 12 }}><b style={{ fontSize: 13 }}>Before you take it over</b><Notes item={item} /></div>}
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </Sheet>
  );
}
