import { useCallback, useEffect, useRef, useState, type DragEvent, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Operation, type Service } from "../api";
import { ago, Crumbs, sourceLine, describeError, Icon, Menu, useConfirm, useReadOnly, useToast } from "../ui";
import { fromDataTransfer, fromFiles, pack, send, siteName, size, tidy, type DropFile } from "../drop";
import { copyText } from "../clipboard";

// Drop: drag a folder (or a .zip) onto the page and it's a site, served as
// files at its generated address. Each drop is a static service in the
// "drops" project; dropping onto one again replaces its files.

export const DROP_PROJECT = "drops";
const MAX = 512 * 1024 * 1024; // the server's upload limit (compressed)

type Phase = "reading" | "packing" | "uploading" | "deploying" | "live" | "failed";
interface Job {
  phase: Phase;
  name: string;
  serviceId?: string;
  update: boolean;
  files?: number;
  bytes?: number;
  archive?: number;
  sent?: number;
  opId?: string;
  hasIndex?: boolean;
  error?: string;
}

const isDrop = (s: Service) => s.project === DROP_PROJECT && s.kind === "static";

export function DropPage() {
  const qc = useQueryClient();
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const platform = useQuery({ queryKey: ["platform"], queryFn: api.platform, retry: false, staleTime: 60_000 });
  const drops = (services.data ?? []).filter(isDrop).sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
  const [job, setJob] = useState<Job | null>(null);
  const busy = !!job && job.phase !== "live" && job.phase !== "failed";

  const op = useQuery({
    queryKey: ["op", job?.opId],
    queryFn: () => api.operation(job!.opId!),
    enabled: !!job?.opId && job.phase === "deploying",
    refetchInterval: 800,
  });
  useEffect(() => {
    const o = op.data;
    if (!o || !job || job.phase !== "deploying" || o.id !== job.opId) return;
    if (o.state === "succeeded" || o.state === "failed") {
      void qc.invalidateQueries({ queryKey: ["services"] });
      setJob((j) => j && { ...j, phase: o.state === "succeeded" ? "live" : "failed", error: o.error });
    }
  }, [op.data, job, qc]);

  // run takes a drop from reading the files to a running deploy.
  const run = useCallback(async (read: () => Promise<{ files: DropFile[]; name: string }>, target?: Service) => {
    if (busy) return;
    const update = !!target;
    let j: Job = { phase: "reading", name: target?.name ?? "", update, serviceId: target?.id };
    const set = (patch: Partial<Job>) => { j = { ...j, ...patch }; setJob(j); };
    setJob(j);
    try {
      const got = await read();
      const files = tidy(got.files);
      if (!files.length) throw new Error("There are no files in what you dropped.");
      set({ phase: "packing", files: files.length, name: target?.name ?? siteName(got.name) });
      const packed = await pack(files, j.name);
      if (packed.archive.size > MAX) throw new Error(`That's ${size(packed.archive.size)} compressed; a drop can be up to 512 MB.`);
      set({ bytes: packed.bytes, archive: packed.archive.size, hasIndex: packed.hasIndex });

      let url: string;
      if (target) {
        url = (await api.uploadUrl(target.id)).url;
      } else {
        const name = await freeName(j.name);
        const created = await api.createUploadService({
          project: DROP_PROJECT, environment: "production", name, upload: true,
          spec: { kind: "static", build: { builder: "none" } },
        });
        url = created.upload.url;
        set({ name, serviceId: created.service.id });
        void qc.invalidateQueries({ queryKey: ["services"] });
      }
      set({ phase: "uploading", sent: 0 });
      const res = await send(url, packed.archive, (sent) => set({ sent }));
      set({ phase: "deploying", opId: res.operation });
      void qc.invalidateQueries({ queryKey: ["services"] });
    } catch (e) {
      const d = describeError(e);
      set({ phase: "failed", error: d.body ? `${d.title}. ${d.body}` : d.title });
    }
  }, [busy, qc]);

  // freeName finds a name not taken in the drops project, creating the
  // project on the first drop.
  const freeName = async (want: string) => {
    const projects = await api.projects();
    if (!projects.some((p) => p.name === DROP_PROJECT)) {
      await api.createProject(DROP_PROJECT);
      void qc.invalidateQueries({ queryKey: ["projects"] });
    }
    const all = await api.services();
    const taken = new Set(all.filter((s) => s.project === DROP_PROJECT).map((s) => s.name));
    if (!taken.has(want)) return want;
    for (let i = 2; ; i++) {
      const n = `${want.slice(0, 40)}-${i}`;
      if (!taken.has(n)) return n;
    }
  };

  const readOnly = useReadOnly();
  const live = job?.serviceId ? (services.data ?? []).find((s) => s.id === job.serviceId) : undefined;
  const noPlatform = platform.isSuccess && !platform.data.domain;

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Drop" }]} /></div>
      <div className="page-head">
        <div>
          <h1>Drop</h1>
          <div className="muted" style={{ marginTop: 6 }}>Drop a folder and it's online. No build, no Git.</div>
        </div>
      </div>

      {noPlatform && (
        <div className="notice">
          <div className="notice-title">Drops need a platform domain for their address</div>
          <div className="muted">Sites still deploy, but answer nowhere until you set one or add a domain to each.{" "}
            <Link to="/settings/domains">Set a platform domain</Link></div>
        </div>
      )}

      {!readOnly && <DropZone disabled={busy} onRead={(read) => run(read)}>
        {job ? <JobView job={job} op={op.data} live={live} onReset={() => setJob(null)} />
          : <ZoneIdle platform={platform.data?.domain} onFiles={(files) => run(() => fromFiles(files))} />}
      </DropZone>}

      {drops.length > 0 && (
        <div className="col-main" style={{ gap: 10 }}>
          <div className="section-label">Sites</div>
          <div className="card table-wrap">
            <table className="t">
              <thead><tr><th>Site</th><th>Address</th><th>Updated</th><th /></tr></thead>
              <tbody>
                {drops.map((s) => <DropRow key={s.id} s={s} busy={busy} onRead={(read) => run(read, s)} />)}
              </tbody>
            </table>
          </div>
          <div className="faint" style={{ fontSize: 12 }}>Drop a folder on a site to replace its files. Each is a service in the <Link to={`/p/${DROP_PROJECT}`}>{DROP_PROJECT}</Link> project.</div>
        </div>
      )}
    </>
  );
}

// DropZone takes drags; read is called with how to get the files.
function DropZone({ disabled, onRead, children }: {
  disabled: boolean; onRead: (read: () => Promise<{ files: DropFile[]; name: string }>) => void; children: ReactNode;
}) {
  const [over, setOver] = useState(false);
  const depth = useRef(0);
  const files = (e: DragEvent) => e.dataTransfer.types.includes("Files");
  return (
    <div className={"dropzone" + (over && !disabled ? " over" : "")}
      onDragEnter={(e) => { if (!files(e)) return; e.preventDefault(); depth.current++; setOver(true); }}
      onDragLeave={() => { if (--depth.current <= 0) { depth.current = 0; setOver(false); } }}
      onDragOver={(e) => { if (files(e)) e.preventDefault(); }}
      onDrop={(e) => {
        e.preventDefault();
        depth.current = 0;
        setOver(false);
        if (disabled) return;
        // The drag's items are gone once the handler returns: read them now.
        const reading = fromDataTransfer(e.dataTransfer);
        onRead(() => reading);
      }}>
      {children}
    </div>
  );
}

// Pickers: the same thing as dragging, for phones and anyone who'd rather click.
function Pickers({ onFiles, compact }: { onFiles: (files: File[]) => void; compact?: boolean }) {
  const folder = useRef<HTMLInputElement>(null);
  const zip = useRef<HTMLInputElement>(null);
  const take = (el: HTMLInputElement | null) => {
    const files = Array.from(el?.files ?? []);
    if (el) el.value = "";
    if (files.length) onFiles(files);
  };
  const dirAttrs = { webkitdirectory: "", directory: "" } as Record<string, string>;
  return (
    <div className="actions ro-hide" style={{ justifyContent: "center" }}>
      <input ref={folder} type="file" hidden multiple {...dirAttrs} onChange={(e) => take(e.currentTarget)} />
      {!compact && <input ref={zip} type="file" hidden accept=".zip,application/zip,.html,text/html" onChange={(e) => take(e.currentTarget)} />}
      <button type="button" className={"btn" + (compact ? " sm" : "")} onClick={() => folder.current?.click()}>{compact ? "Update" : "Choose folder"}</button>
      {!compact && <button type="button" className="btn" onClick={() => zip.current?.click()}>Choose .zip</button>}
    </div>
  );
}

function ZoneIdle({ platform, onFiles }: { platform?: string; onFiles: (files: File[]) => void }) {
  return (
    <div className="drop-idle">
      <span className="drop-icon"><Icon name="drop" size={26} /></span>
      <div className="drop-title">Drop a folder or .zip here</div>
      <div className="muted" style={{ fontSize: 13 }}>
        Its index.html is the home page.{platform ? <> It gets an address under <span className="mono">{platform}</span>.</> : null}
      </div>
      <Pickers onFiles={onFiles} />
    </div>
  );
}

const phases: { key: Phase; label: string }[] = [
  { key: "reading", label: "Read files" },
  { key: "packing", label: "Pack" },
  { key: "uploading", label: "Upload" },
  { key: "deploying", label: "Publish" },
];

function JobView({ job, op, live, onReset }: { job: Job; op?: Operation; live?: Service; onReset: () => void }) {
  const toast = useToast();
  const at = phases.findIndex((p) => p.key === job.phase);
  const url = live?.urls?.[0];
  const svcPath = live ? `/p/${live.project}/${live.environment}/${live.name}` : undefined;

  if (job.phase === "live") {
    return (
      <div className="drop-done">
        <span className="pill ok">{job.update ? "Updated" : "Live"}</span>
        <div className="drop-title mono" style={{ wordBreak: "break-all" }}>{job.name}</div>
        {url ? (
          <div className="drop-url">
            <a href={url} target="_blank" rel="noreferrer" className="mono">{url.replace(/^https?:\/\//, "")}</a>
            <button type="button" className="icon-btn" aria-label="Copy address" onClick={() => {
              void copyText(url).then(() => toast({ title: "Address copied" }));
            }}><Icon name="copy" /></button>
          </div>
        ) : (
          <div className="muted" style={{ fontSize: 13 }}>No address yet: <Link to="/settings/domains">set a platform domain</Link>{svcPath && <> or <Link to={`${svcPath}/settings`}>add a domain</Link></>}.</div>
        )}
        <div className="muted" style={{ fontSize: 13 }}>{job.files} file{job.files === 1 ? "" : "s"} · {size(job.bytes ?? 0)}{job.hasIndex === false && " · no index.html at the top, so / shows 404"}</div>
        <div className="actions" style={{ justifyContent: "center" }}>
          {url && <a className="btn primary" href={url} target="_blank" rel="noreferrer"><Icon name="external" /> Open site</a>}
          {svcPath && <Link className="btn" to={svcPath}>Service</Link>}
          <button type="button" className="btn" onClick={onReset}>Drop another</button>
        </div>
      </div>
    );
  }

  return (
    <div className="drop-job">
      <div className="drop-title mono" style={{ wordBreak: "break-all" }}>{job.name || "Reading…"}</div>
      <ol className="steps" style={{ width: "100%", maxWidth: 360 }}>
        {phases.map((p, i) => {
          const failed = job.phase === "failed" && i === Math.max(at, failedAt(job));
          const done = job.phase !== "failed" ? i < at : i < failedAt(job);
          const running = i === at && job.phase !== "failed";
          return (
            <li key={p.key} style={{ color: done || running || failed ? "var(--text)" : "var(--faint)" }}>
              <span className="step-mark" style={{
                background: failed ? "var(--bad-bg)" : done ? "var(--ok-bg)" : running ? "var(--accent-bg)" : "var(--surface-3)",
                color: failed ? "var(--bad)" : done ? "var(--ok)" : running ? "var(--accent)" : "var(--muted)",
              }}>
                {running ? <span className="spinner" style={{ width: 10, height: 10 }} /> : failed ? "✕" : done ? "✓" : ""}
              </span>
              {p.label}
              <span className="faint" style={{ marginLeft: "auto", fontSize: 12 }}>{detail(p.key, job, op)}</span>
            </li>
          );
        })}
      </ol>
      {job.phase === "uploading" && job.archive ? (
        <div className="op-bar" style={{ width: "100%", maxWidth: 360 }}><span style={{ width: `${Math.min(100, ((job.sent ?? 0) / job.archive) * 100)}%`, background: "var(--accent)" }} /></div>
      ) : null}
      {job.phase === "failed" && (
        <>
          <div className="error-box" style={{ maxWidth: 520 }}><b>Failed:</b> {job.error ?? "the deploy failed"}</div>
          <div className="actions" style={{ justifyContent: "center" }}>
            {job.opId && live && <Link className="btn" to={`/p/${live.project}/${live.environment}/${live.name}/deployments?op=${job.opId}`}>Build log</Link>}
            <button type="button" className="btn" onClick={onReset}>Try again</button>
          </div>
        </>
      )}
    </div>
  );
}

// failedAt: the step a failed job stopped on.
function failedAt(job: Job): number {
  if (job.opId) return 3;
  if (job.sent !== undefined) return 2;
  if (job.files !== undefined && job.archive === undefined) return 1;
  if (job.archive !== undefined) return 2;
  return 0;
}

function detail(k: Phase, job: Job, op?: Operation): string {
  switch (k) {
    case "reading": return job.files !== undefined ? `${job.files} file${job.files === 1 ? "" : "s"}` : "";
    case "packing": return job.archive !== undefined ? `${size(job.bytes ?? 0)} → ${size(job.archive)}` : "";
    case "uploading": return job.archive !== undefined && job.sent !== undefined ? `${Math.round(((job.sent ?? 0) / job.archive) * 100)}%` : "";
    case "deploying": {
      const st = op?.steps.find((s) => s.state === "running");
      return job.phase === "deploying" ? st?.name ?? "Queued" : "";
    }
  }
  return "";
}

function DropRow({ s, busy, onRead }: { s: Service; busy: boolean; onRead: (read: () => Promise<{ files: DropFile[]; name: string }>) => void }) {
  const qc = useQueryClient();
  const nav = useNavigate();
  const ask = useConfirm();
  const toast = useToast();
  const [over, setOver] = useState(false);
  const url = s.urls?.[0];
  const to = `/p/${s.project}/${s.environment}/${s.name}`;
  const waiting = s.spec?.git?.repo === "upload:waiting";
  return (
    <tr className={over ? "drop-over" : undefined}
      onDragOver={(e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); e.stopPropagation(); setOver(true); } }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => {
        e.preventDefault(); e.stopPropagation(); setOver(false);
        if (busy) return;
        const reading = fromDataTransfer(e.dataTransfer);
        onRead(() => reading);
      }}>
      <td>
        <div>
          <Link to={to} className="svc-name">{s.name}</Link>
          <div className="svc-sub">{s.activeOperationId ? "Publishing…" : waiting ? "Waiting for files" : s.deployedRevision ? sourceLine(s) : "Not published"}</div>
        </div>
      </td>
      <td>{url ? <a href={url} target="_blank" rel="noreferrer" className="mono" style={{ fontSize: 12.5 }}>{url.replace(/^https?:\/\//, "")}</a> : <span className="faint">—</span>}</td>
      <td className="muted" style={{ fontSize: 13 }}>{ago(s.updatedAt)}</td>
      <td style={{ textAlign: "right" }}>
        <div className="actions" style={{ justifyContent: "flex-end", flexWrap: "nowrap" }}>
          {!busy && <Pickers compact onFiles={(files) => onRead(() => fromFiles(files))} />}
          <Menu label={`More actions for ${s.name}`} items={[
            ...(url ? [{ label: "Copy address", onSelect: () => void copyText(url).then(() => toast({ title: "Address copied" })) }] : []),
            { label: "Open service", onSelect: () => nav(to) },
            "sep",
            { label: "Delete", danger: true, onSelect: () => void ask({
              title: `Delete ${s.name}?`, body: "The site goes offline and its files are removed.", confirmLabel: "Delete", busyLabel: "Deleting", danger: true,
              run: async () => { await api.deleteService(s.id, true); await qc.invalidateQueries({ queryKey: ["services"] }); },
            }) },
          ]} />
        </div>
      </td>
    </tr>
  );
}
