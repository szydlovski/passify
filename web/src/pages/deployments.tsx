import { Link, useSearchParams } from "react-router";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { ago, Crumbs, duration, Empty, OpState, opTitle, useTick, useWho } from "../ui";
import type { ReactNode } from "react";
import type { Operation } from "../api";
import { SkelRows, Waiting } from "../loading";

const PAGE = 25;

// Activity: every deploy, restart, rollback and backup restore, newest
// first, narrowed by project or to the failures.
export function Deployments() {
  useTick();
  const [params, setParams] = useSearchParams();
  const page = Math.max(1, Number(params.get("page")) || 1);
  const project = params.get("project") ?? "";
  const failed = params.get("failed") === "1";
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects }).data ?? [];
  // One extra row says whether a next page exists without a count query.
  const ops = useQuery({
    queryKey: ["ops", "all", "page", page, project, failed],
    queryFn: () => api.operations({ limit: PAGE + 1, offset: (page - 1) * PAGE, project: project || undefined, state: failed ? "failed" : undefined }),
    placeholderData: keepPreviousData,
  });
  const rows = (ops.data ?? []).slice(0, PAGE);
  const hasNext = (ops.data?.length ?? 0) > PAGE;
  const set = (patch: Record<string, string>) => {
    const next: Record<string, string> = { project, failed: failed ? "1" : "", page: "", ...patch };
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(next)) if (v && !(k === "page" && v === "1")) out[k] = v;
    setParams(out);
  };
  const filtered = !!project || failed;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Activity" }]} /></div>
      <div className="page-head">
        <h1>Activity</h1>
        <div className="actions">
          <select className="select" style={{ width: "auto" }} value={project} aria-label="Project" onChange={(e) => set({ project: e.target.value })}>
            <option value="">All projects</option>
            {projects.map((p) => <option key={p.id} value={p.name}>{p.name}</option>)}
          </select>
          <div className="seg" role="tablist" aria-label="Result">
            <button type="button" className={!failed ? "on" : ""} onClick={() => set({ failed: "" })}>All</button>
            <button type="button" className={failed ? "on" : ""} onClick={() => set({ failed: "1" })}>Failed</button>
          </div>
        </div>
      </div>
      {!ops.data ? <Waiting q={ops} what="the activity" skel={<SkelRows rows={8} />} /> : ops.data.length === 0 && page === 1 ? (
        <Empty title={filtered ? "Nothing matches" : "No operations yet"}>
          {filtered ? "No operations match these filters." : "Every deploy, restart, stop and rollback shows up here, whoever started it."}
        </Empty>
      ) : (
        <OpsTable ops={rows}>
          {(page > 1 || hasNext) && (
            <div className="pager">
              <span className="muted">
                {rows.length ? `${(page - 1) * PAGE + 1}–${(page - 1) * PAGE + rows.length}` : "No more operations"}
                {ops.isPlaceholderData && <span className="spinner" style={{ width: 10, height: 10, marginLeft: 8 }} />}
              </span>
              <span style={{ display: "flex", gap: 8 }}>
                <button type="button" className="btn sm" disabled={page <= 1} onClick={() => set({ page: String(page - 1) })}>← Newer</button>
                <button type="button" className="btn sm" disabled={!hasNext} onClick={() => set({ page: String(page + 1) })}>Older →</button>
              </span>
            </div>
          )}
        </OpsTable>
      )}
    </>
  );
}

// OpsTable lists operations; outside a project it has a Project column.
export function OpsTable({ ops, inProject, children }: { ops: Operation[]; inProject?: boolean; children?: ReactNode }) {
  const who = useWho();
  return (
    <div className="card">
      <div className="table-wrap">
      <table className="t">
        <thead><tr><th>What</th>{!inProject && <th>Project</th>}<th>Service</th><th>Result</th><th>By</th><th>When</th></tr></thead>
        <tbody>
          {ops.map((o) => {
            const [p, e, s] = o.target.split(".");
            return (
              <tr key={o.id}>
                <td>
                  <Link to={`/p/${p}/${e}/${s}/deployments?op=${o.id}`} style={{ color: "var(--text-strong)", fontWeight: 500 }} title={o.id}>{opTitle(o)}</Link>
                </td>
                {!inProject && <td><Link to={`/p/${p}`} style={{ color: "var(--text-2)" }}>{p}</Link></td>}
                <td><Link to={`/p/${p}/${e}/${s}`} style={{ color: "var(--text-2)" }}>{!inProject && <span className="muted">{e} / </span>}{s}</Link></td>
                <td><OpState op={o} />{o.error && o.state === "failed" && <div className="muted" style={{ fontSize: 12, maxWidth: 320, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }} title={o.error}>{o.error}</div>}</td>
                <td className="muted" style={{ fontSize: 13 }}>{who(o.actor)}</td>
                <td className="muted" style={{ fontSize: 13 }} title={duration(o.startedAt, o.finishedAt) ? `took ${duration(o.startedAt, o.finishedAt)}` : undefined}>{ago(o.createdAt)}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      </div>
      {children}
    </div>
  );
}
