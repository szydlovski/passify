import { useEffect, useState } from "react";
import { useNavigate } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { api, type Plan, type Service, type Spec } from "../../api";
import { describeError, Dialog, isStale, useToast } from "../../ui";
import { ChangeList } from "../../changes";

export function ReviewDialog({ s, spec, baseRev, onClose, onSaved }: {
  s: Service; spec: Spec; baseRev: number; onClose: () => void; onSaved: (s: Service) => void;
}) {
  const [plan, setPlan] = useState<Plan | null>(null);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const [saving, setSaving] = useState<"save" | "deploy" | null>(null);
  const toast = useToast();
  const nav = useNavigate();
  const qc = useQueryClient();

  useEffect(() => {
    api.plan(s.id, spec).then(setPlan).catch((e) => setErr(describeError(e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const save = async (deploy: boolean) => {
    if (saving) return;
    setSaving(deploy ? "deploy" : "save");
    try {
      const res = await api.putSpec(s.id, spec, baseRev, deploy);
      toast({ title: deploy ? `Saved r${res.service.revision}, deploying` : `Saved r${res.service.revision}` });
      onSaved(res.service);
      if (res.operation) nav(`/p/${s.project}/${s.environment}/${s.name}/deployments?op=${res.operation.id}`);
    } catch (e) {
      if (isStale(e)) {
        void qc.invalidateQueries({ queryKey: ["service"] });
        setErr({ title: "Someone else saved this service meanwhile", body: "Nothing was overwritten. Close this and choose Discard to load their settings, then make your change again." });
      } else setErr(describeError(e));
      setSaving(null);
    }
  };

  const effect = plan?.effect;
  const neverDeployed = s.deployedRevision === 0;
  const deployLabel = effect === "routes" ? "Save & update routes" : "Save & deploy";
  return (
    <Dialog title="Review changes" onClose={() => !saving && onClose()} footer={
      <>
        <button type="button" className="btn" onClick={onClose} disabled={!!saving}>Keep editing</button>
        {effect !== "none" && !neverDeployed && (
          <button type="button" className="btn" disabled={!plan || !!saving} onClick={() => save(false)}>
            {saving === "save" ? <><span className="spinner" /> Saving…</> : "Save only"}
          </button>
        )}
        <button type="button" className="btn primary" disabled={!plan || !!saving || (effect !== "none" && !!s.activeOperationId && !neverDeployed)}
          onClick={() => save(effect !== "none" && !neverDeployed)}>
          {saving === "deploy" ? <><span className="spinner" /> Saving…</> : effect === "none" || neverDeployed ? "Save" : deployLabel}
        </button>
      </>
    }>
      {!plan && !err && <div className="muted"><span className="spinner" /> Working out what changes…</div>}
      {err && <div className="error-box" style={{ whiteSpace: "pre-line" }}><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
      {plan && (
        <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div style={{ fontSize: 14 }}>{plan.summary}</div>
          {plan.warnings?.map((w) => <div key={w} className="notice" style={{ fontSize: 13, display: "block", padding: "10px 14px" }}><b>{/Cloudflare|DNS zone/.test(w) ? "Domain won't reach this server." : "Data stays behind."}</b> {w}</div>)}
          {plan.changes.length > 0 && <ChangeList changes={plan.changes} />}
          <div className="muted" style={{ fontSize: 12 }}>
            {effect === "routes" ? (s.kind === "static" ? "Only routing changes: the same build keeps serving." : "Only routing changes: containers keep running.") :
              effect === "rebuild" ? (s.kind === "static" ? "Deploying builds the site again, then switches to it at once." : "Deploying builds a new image, then swaps containers with no downtime.") :
                effect === "redeploy" ? "Deploying starts new containers with these settings, then retires the old ones." :
                  "Nothing to deploy."}
            {s.activeOperationId && effect !== "none" && " Another operation is running: you can save now and deploy when it finishes."}
            {" "}Saved settings become revision r{s.revision + 1}; any revision can be rolled back.
          </div>
        </div>
      )}
    </Dialog>
  );
}
