import { KeptCopies } from "./upgrade";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, type Service, type SpecFile, type Volume } from "../../api";
import { ago, Icon } from "../../ui";
import { bytes } from "../../metrics";
import type { Edit } from "./draft";
import { Skel, Waiting } from "../../loading";

export function VolumesTab({ s, e }: { s: Service; e: Edit }) {
  const key = ["service", s.id, "volumes", s.deployedRevision, s.status.state];
  const live = useQuery({ queryKey: key, queryFn: () => api.volumes(s.id) });
  // Sizes make Docker walk every volume, so they arrive separately.
  const sized = useQuery({ queryKey: [...key, "size"], queryFn: () => api.volumes(s.id, true), staleTime: 30_000, meta: { quiet: true }, enabled: !!live.data?.length });
  const sizeOf = (name?: string) => sized.data?.find((m) => m.name === name)?.size ?? -1;
  const vols = e.draft.volumes ?? [];
  const editable = s.kind === "app";
  const setVol = (i: number, patch: Partial<Volume>) => e.set((d) => ({ ...d, volumes: (d.volumes ?? []).map((v, j) => (j === i ? { ...v, ...patch } : v)) }));

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <KeptCopies s={s} />
      <div className="card table-wrap">
        <div className="card-head" style={{ padding: "14px 18px 0" }}>
          <div className="card-title">Mounted now</div>
          <button type="button" className="btn sm" disabled={live.isFetching || sized.isFetching} onClick={() => { live.refetch(); sized.refetch(); }}>{sized.isFetching ? "Measuring…" : "Refresh"}</button>
        </div>
        {!live.data ? <div style={{ padding: "10px 18px 18px" }}><Waiting q={live} what="the volumes" skel={<Skel w="60%" />} /></div> : live.data.length === 0 ? (
          <div className="muted" style={{ padding: "10px 18px 18px", fontSize: 13 }}>
            {s.deployedRevision ? "No volumes: nothing this service writes survives a redeploy." : "Deploy the service to see its volumes."}
          </div>
        ) : (
          <table className="t">
            <thead><tr><th>Volume</th><th>Mounted at</th><th className="num">Size</th><th>Used by</th><th>Created</th></tr></thead>
            <tbody>
              {live.data.map((m) => (
                <tr key={m.kind + (m.name ?? m.source) + m.target}>
                  <td>
                    {/[\/]files[\/]svc_[^\/]+[\/]r\d+[\/]/.test(m.source) ? (
                      <>
                        <span className="mono" style={{ color: "var(--text-strong)", fontSize: 12.5 }}>{m.source.split(/[\/]/).pop()!.replace(/^\d+-/, "")}</span>
                        <div className="faint" style={{ fontSize: 11 }}>file from Files below · read-only</div>
                      </>
                    ) : (
                      <>
                        <span className="mono" style={{ color: "var(--text-strong)", fontSize: 12.5 }}>{m.kind === "volume" ? m.name : m.source}</span>
                        <div className="faint" style={{ fontSize: 11 }}>{m.kind === "volume" ? "Docker volume" : "folder on the server"}{m.readOnly ? " · read-only" : ""}</div>
                      </>
                    )}
                  </td>
                  <td className="mono" style={{ fontSize: 12.5 }}>{m.target}</td>
                  <td className="num mono" style={{ fontSize: 12.5 }}>{m.kind !== "volume" ? "—" : sizeOf(m.name) >= 0 ? bytes(sizeOf(m.name)) : sized.isFetching ? <span className="spinner" /> : "—"}</td>
                  <td className="muted" style={{ fontSize: 13 }}>{m.usedBy.join(", ")}</td>
                  <td className="muted" style={{ fontSize: 13 }}>{m.createdAt ? ago(m.createdAt) : "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      <div className="card card-pad">
        <div className="card-head">
          <div className="card-title">Configured volumes</div>
          {editable && <button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...d, volumes: [...(d.volumes ?? []), { name: "", target: "" }] }))}><Icon name="plus" size={13} /> Add volume</button>}
        </div>
        {s.kind === "database" && <div className="muted" style={{ fontSize: 13 }}>The database keeps its data in a volume Passify creates and names for it. Deleting the service keeps it unless you choose otherwise.</div>}
        {s.kind === "compose" && <div className="muted" style={{ fontSize: 13 }}>Volumes come from the compose file's <span className="mono">volumes:</span> sections. Named volumes are kept across deploys.</div>}
        {editable && vols.length === 0 && <div className="muted" style={{ fontSize: 13 }}>None. Add one for anything the app must keep across deploys, such as uploads or a SQLite file.</div>}
        {editable && vols.map((v, i) => (
          <div key={i} className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "2 1 180px" }}><span>{v.source !== undefined && !v.name ? "Folder on the server" : "Volume name"}</span>
              <input className="input mono" value={v.name ?? v.source ?? ""} placeholder="uploads"
                onChange={(ev) => { const x = ev.target.value; setVol(i, x.startsWith("/") ? { source: x, name: undefined } : { name: x, source: undefined }); }} /></label>
            <label className="field" style={{ flex: "2 1 180px" }}><span>Mounted at</span>
              <input className="input mono" value={v.target} placeholder="/app/uploads" onChange={(ev) => setVol(i, { target: ev.target.value })} /></label>
            <label className="check" style={{ height: 38 }}><input type="checkbox" checked={!!v.readOnly} onChange={(ev) => setVol(i, { readOnly: ev.target.checked || undefined })} /> Read-only</label>
            <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove volume" title="Remove"
              onClick={() => e.set((d) => ({ ...d, volumes: (d.volumes ?? []).filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
          </div>
        ))}
        {editable && <small className="muted" style={{ fontSize: 12 }}>A name makes a Docker volume. A path starting with <span className="mono">/</span> mounts that folder of the server instead.</small>}
      </div>
      <FilesCard s={s} e={e} />
    </div>
  );
}

// FilesCard edits files Passify writes and mounts read-only: certificates,
// keys, small config files. Nothing has to be placed on the server by hand.
function FilesCard({ s, e }: { s: Service; e: Edit }) {
  const files = e.draft.files ?? [];
  const [shown, setShown] = useState<Set<number>>(new Set());
  const stacks = useQuery({ queryKey: ["service", s.id, "containers"], queryFn: () => api.containers(s.id), enabled: s.kind === "compose" });
  const setFile = (i: number, patch: Partial<SpecFile>) => e.set((d) => ({ ...d, files: (d.files ?? []).map((f, j) => (j === i ? { ...f, ...patch } : f)) }));
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Files</div>
          <div className="muted" style={{ fontSize: 13 }}>Written by Passify and mounted read-only on every deploy. Stored encrypted with the service's settings.</div>
        </div>
        <button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...d, files: [...(d.files ?? []), { target: "", content: "" }] }))}><Icon name="plus" size={13} /> Add file</button>
      </div>
      {files.length === 0 && <div className="muted" style={{ fontSize: 13 }}>None. Use this for a CA certificate, a key, or a config file the image expects at a path.</div>}
      {files.map((f, i) => {
        const hidden = f.secret && !shown.has(i);
        return (
          <div key={i} className="file-row">
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 240px" }}><span>Path in the container</span>
                <input className="input mono" value={f.target} placeholder="/etc/app/ca.pem" onChange={(ev) => setFile(i, { target: ev.target.value })} /></label>
              {s.kind === "compose" && (
                <label className="field" style={{ flex: "1 1 140px" }}><span>Compose service</span>
                  <input className="input mono" value={f.service ?? ""} placeholder="all" list={`svc-${s.id}`} onChange={(ev) => setFile(i, { service: ev.target.value || undefined })} />
                  <datalist id={`svc-${s.id}`}>{(stacks.data ?? []).map((c) => <option key={c} value={c} />)}</datalist></label>
              )}
              <label className="field" style={{ flex: "0 0 90px" }}><span>Mode</span>
                <input className="input mono" value={f.mode ?? ""} placeholder="0444" onChange={(ev) => setFile(i, { mode: ev.target.value || undefined })} /></label>
              <label className="check" style={{ height: 38 }}><input type="checkbox" checked={!!f.secret} onChange={(ev) => setFile(i, { secret: ev.target.checked || undefined })} /> Secret</label>
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label="Remove file" title="Remove"
                onClick={() => e.set((d) => ({ ...d, files: (d.files ?? []).filter((_, j) => j !== i) }))}><Icon name="x" size={15} /></button>
            </div>
            {hidden ? (
              <button type="button" className="btn sm" style={{ alignSelf: "flex-start" }} onClick={() => setShown((x) => new Set(x).add(i))}>
                <Icon name="eye" size={13} /> Show {f.content.split("\n").length} hidden lines</button>
            ) : (
              <textarea className="textarea mono code" rows={Math.min(14, Math.max(4, f.content.split("\n").length + 1))} value={f.content}
                spellCheck={false} aria-label={`Content of ${f.target || "file"}`} placeholder="Paste the file's content"
                onChange={(ev) => setFile(i, { content: ev.target.value })} />
            )}
          </div>
        );
      })}
    </div>
  );
}
