import { Link, useSearchParams } from "react-router";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { ago, Crumbs, duration, Empty, OpState, opTitle, useTick } from "../ui";
import type { ReactNode } from "react";
import type { Operation } from "../api";

const PAGE = 25;

export function Deployments() {
  useTick();
  const [params, setParams] = useSearchParams();
  const page = Math.max(1, Number(params.get("page")) || 1);
  // One extra row says whether a next page exists without a count query.
  const ops = useQuery({
    queryKey: ["ops", "all", "page", page],
    queryFn: () => api.operations({ limit: PAGE + 1, offset: (page - 1) * PAGE }),
    placeholderData: keepPreviousData,
  });
  const rows = (ops.data ?? []).slice(0, PAGE);
  const hasNext = (ops.data?.length ?? 0) > PAGE;
  const go = (n: number) => setParams(n > 1 ? { page: String(n) } : {});
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Deployments" }]} /></div>
      <div className="page-head"><h1>Deployments</h1></div>
      {ops.data?.length === 0 && page === 1 ? (
        <Empty title="No operations yet">Every deploy, restart, stop and rollback shows up here, whoever started it.</Empty>
      ) : (
        <OpsTable ops={rows}>
          {(page > 1 || hasNext) && (
            <div className="pager">
              <span className="muted">
                {rows.length ? `${(page - 1) * PAGE + 1}–${(page - 1) * PAGE + rows.length}` : "No more operations"}
                {ops.isPlaceholderData && <span className="spinner" style={{ width: 10, height: 10, marginLeft: 8 }} />}
              </span>
              <span style={{ display: "flex", gap: 8 }}>
                <button type="button" className="btn sm" disabled={page <= 1} onClick={() => go(page - 1)}>← Newer</button>
                <button type="button" className="btn sm" disabled={!hasNext} onClick={() => go(page + 1)}>Older →</button>
              </span>
            </div>
          )}
        </OpsTable>
      )}
    </>
  );
}

// OpsTable lists operations; inside a project the project prefix is dropped.
export function OpsTable({ ops, inProject, children }: { ops: Operation[]; inProject?: boolean; children?: ReactNode }) {
  return (
    <div className="card">
      <div className="table-wrap">
      <table className="t">
        <thead><tr><th>Operation</th><th>Service</th><th>Result</th><th>By</th><th>When</th><th>Took</th></tr></thead>
        <tbody>
          {ops.map((o) => {
            const [p, e, s] = o.target.split(".");
            return (
              <tr key={o.id}>
                <td>
                  <Link to={`/p/${p}/${e}/${s}/deployments?op=${o.id}`} style={{ color: "var(--text-strong)", fontWeight: 500 }}>{opTitle(o)}</Link>
                  <div className="mono faint" style={{ fontSize: 11 }}>{o.id}</div>
                </td>
                <td><Link to={`/p/${p}/${e}/${s}`} style={{ color: "var(--text-2)" }}>{!inProject && <span className="muted">{p} / {e} / </span>}{s}</Link></td>
                <td><OpState op={o} />{o.error && o.state === "failed" && <div className="muted" style={{ fontSize: 12, maxWidth: 320, overflow: "hidden", textOverflow: "ellipsis" }}>{o.error}</div>}</td>
                <td className="muted" style={{ fontSize: 13 }}>{o.actor}</td>
                <td className="muted" style={{ fontSize: 13 }}>{ago(o.createdAt)}</td>
                <td className="mono muted" style={{ fontSize: 12 }}>{duration(o.startedAt, o.finishedAt)}</td>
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
