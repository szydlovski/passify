import { useNavigate, useSearchParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type Service } from "../../api";
import { ActionButton, ago, describeError, Empty, LogView, OpState, opTitle, Steps, useWho, useOperation, useToast } from "../../ui";
import { DeployButton } from "./deployButton";
import { isGone, SkelRows, Waiting } from "../../loading";

export function DeploymentsTab({ s }: { s: Service }) {
  const [params, setParams] = useSearchParams();
  const ops = useQuery({ queryKey: ["ops", "service", s.id, "all"], queryFn: () => api.operations({ service: s.id, limit: 50 }) });
  const revs = useQuery({ queryKey: ["service", s.id, "revisions"], queryFn: () => api.revisions(s.id) });
  const deps = useQuery({ queryKey: ["service", s.id, "deployments", s.deployedRevision, s.liveImage], queryFn: () => api.deployments(s.id) });
  const selected = params.get("op") ?? s.activeOperationId ?? ops.data?.[0]?.id;
  const opQ = useOperation(selected);
  const op = opQ.data;
  const toast = useToast();
  const nav = useNavigate();
  const who = useWho();

  if (!ops.data) return <Waiting q={ops} what="the deployments" skel={<SkelRows />} />;
  if (ops.data.length === 0) return <Empty title="No deployments yet" action={<DeployButton s={s} />} />;

  return (
    <div className="columns">
      <div className="col-main">
        {!op && (opQ.error && isGone(opQ.error) ? <Empty title="This operation is no longer kept" /> : <Waiting q={opQ} what="this operation" />)}
        {op && (
          <>
            <div className="card card-pad">
              <div className="card-head">
                <div>
                  <div className="card-title">{opTitle(op)}</div>
                  <div className="muted" style={{ fontSize: 13 }}>{who(op.actor)} · {ago(op.createdAt)} · <OpState op={op} /></div>
                </div>
                {op.state === "running" && (
                  <button type="button" className="btn sm danger" onClick={() => api.cancel(op.id).catch((e) => toast({ ...describeError(e), bad: true }))}>
                    Cancel
                  </button>
                )}
              </div>
              <Steps op={op} />
              {op.error && <div className="error-box"><b>Failed:</b> {op.error}</div>}
            </div>
            <LogView opId={op.id} live={op.state === "running"} />
          </>
        )}
      </div>
      <aside className="col-side">
        <div className="section-label">Operations</div>
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          {(ops.data ?? []).map((o) => (
            <button key={o.id} type="button" className="op-row" style={{ textAlign: "left", cursor: "pointer", borderColor: o.id === selected ? "var(--line-2)" : undefined, background: o.id === selected ? "var(--surface-3)" : undefined }}
              onClick={() => setParams({ op: o.id })}>
              <div className="top"><span style={{ fontWeight: 500 }}>{opTitle(o)}</span><OpState op={o} /></div>
              <div className="meta">{who(o.actor)} · {ago(o.createdAt)}</div>
            </button>
          ))}
        </div>
        {deps.data && deps.data.deployments.length > 1 ? (
          <>
            <div className="section-label" style={{ marginTop: 8 }}>Deployments</div>
            {deps.data.deployments.map((d) => (
              <div key={d.id} className="op-row" style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                <div style={{ minWidth: 0 }}>
                  <div style={{ fontWeight: 500, fontSize: 13 }}>
                    r{d.revision}{d.commit && <span className="mono muted"> · {d.commit}</span>}{" "}
                    {d.live && <span className="pill ok" style={{ height: 20 }}>live</span>}
                  </div>
                  <div className="meta">{who(d.actor)} · {ago(d.createdAt)}</div>
                </div>
                {!d.live && (
                  <ActionButton label="Roll back" busyLabel="Rolling back" kind="rollback" variant="sm" service={s}
                    confirm={{
                      title: `Roll back to r${d.revision}${d.commit ? ` (${d.commit})` : ""}?`,
                      body: d.instant
                        ? <>Its build is still on the server, so nothing is fetched or built: {s.kind === "static" ? "the site switches at once" : "it starts in seconds"}. The settings from r{d.revision} come back as a new revision, so this can be undone.</>
                        : <>Its build is gone, so it is built again{s.spec?.git ? ` from the current ${s.spec.git.branch}` : ""}. The settings from r{d.revision} come back as a new revision, so this can be undone.</>,
                    }}
                    run={() => api.rollback(s.id, { deployment: d.id })}
                    onStarted={(o) => nav(`?op=${o.id}`)} />
                )}
              </div>
            ))}
          </>
        ) : revs.data && revs.data.revisions.length > 1 && (
          <>
            <div className="section-label" style={{ marginTop: 8 }}>Revisions</div>
            {revs.data.revisions.map((r) => (
              <div key={r.revision} className="op-row" style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between" }}>
                <div>
                  <div style={{ fontWeight: 500, fontSize: 13 }}>
                    r{r.revision}{" "}
                    {r.revision === revs.data!.deployed && <span className="pill ok" style={{ height: 20 }}>live</span>}
                  </div>
                  <div className="meta">{who(r.actor)} · {ago(r.createdAt)}</div>
                </div>
                {r.revision !== revs.data!.deployed && (
                  <ActionButton label="Roll back" busyLabel="Rolling back" kind="rollback" variant="sm" service={s}
                    confirm={{ title: `Roll back to r${r.revision}?`, body: <>Deploys the settings from r{r.revision} again as a new revision, so this rollback can itself be undone.{r.instant ? " Its build is still on the server, so nothing is rebuilt." : ""}</> }}
                    run={() => api.rollback(s.id, { revision: r.revision })}
                    onStarted={(o) => nav(`?op=${o.id}`)} />
                )}
              </div>
            ))}
          </>
        )}
      </aside>
    </div>
  );
}
