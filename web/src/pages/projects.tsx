import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { Crumbs, describeError, Dialog, Empty, useToast } from "../ui";
import { TemplateDialog } from "../stack";
import { Skel, SkelCards, Waiting } from "../loading";

export function Projects() {
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const [creating, setCreating] = useState(false);
  const [fromTemplate, setFromTemplate] = useState(false);

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Projects" }]} /></div>
      <div className="page-head">
        <h1>Projects</h1>
        <div className="actions">
          <button type="button" className="btn" onClick={() => setFromTemplate(true)}>From template</button>
          <button type="button" className="btn primary" onClick={() => setCreating(true)}>New project</button>
        </div>
      </div>
      {projects.data?.length === 0 && (
        <Empty title="No projects yet" action={<button type="button" className="btn primary" onClick={() => setCreating(true)}>New project</button>}>
          A project groups the services of one product, with an environment for each stage.
        </Empty>
      )}
      {!projects.data && <Waiting q={projects} what="the projects" skel={<SkelCards />} />}
      <div className="grid-cards">
        {(projects.data ?? []).map((p) => {
          const svcs = (services.data ?? []).filter((s) => s.projectId === p.id);
          const running = svcs.filter((s) => s.status.state === "running").length;
          const busy = svcs.some((s) => s.activeOperationId);
          const broken = svcs.filter((s) => ["missing", "restarting"].includes(s.status.state) && s.deployedRevision > 0).length;
          return (
            <Link key={p.id} to={`/p/${p.name}`} className="card project-card">
              <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
                <span style={{ fontWeight: 600, fontSize: 16, color: "var(--text-strong)" }}>{p.name}</span>
                {busy ? <span className="pill info"><span className="spinner" style={{ width: 9, height: 9 }} /> Deploying</span>
                  : broken ? <span className="pill bad">{broken} down</span>
                  : !services.data ? <Skel w={64} h={18} />
                  : svcs.length ? <span className="pill ok">{running}/{svcs.length} running</span> : <span className="pill idle">Empty</span>}
              </div>
              <div className="muted" style={{ fontSize: 13 }}>
                {services.data && <>{svcs.length} service{svcs.length === 1 ? "" : "s"} · </>}{p.environments.map((e) => e.name).join(", ")}
              </div>
              <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                {svcs.slice(0, 6).map((s) => <span key={s.id} className="mono" style={{ fontSize: 11, padding: "2px 7px", borderRadius: 6, background: "var(--surface-3)", color: "var(--text-3)" }}>{s.name}</span>)}
                {svcs.length > 6 && <span className="faint" style={{ fontSize: 11 }}>+{svcs.length - 6}</span>}
              </div>
            </Link>
          );
        })}
      </div>
      {creating && <NewProjectDialog onClose={() => setCreating(false)} />}
      {fromTemplate && <TemplateDialog onClose={() => setFromTemplate(false)} />}
    </>
  );
}

function NewProjectDialog({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState("");
  const [sending, setSending] = useState(false);
  const qc = useQueryClient();
  const nav = useNavigate();
  const toast = useToast();
  const submit = async () => {
    if (sending || !name) return;
    setSending(true);
    try {
      const p = await api.createProject(name);
      await qc.invalidateQueries({ queryKey: ["projects"] });
      onClose();
      nav(`/p/${p.name}`);
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      setSending(false);
    }
  };
  return (
    <Dialog title="New project" onClose={onClose}
      footer={<>
        <button type="button" className="btn" onClick={onClose}>Cancel</button>
        <button type="button" className="btn primary" disabled={!name || sending} onClick={submit}>
          {sending ? <><span className="spinner" /> Creating…</> : "Create project"}
        </button>
      </>}>
      <label className="field">
        <span>Name</span>
        <input className="input" autoFocus value={name} placeholder="pipeville-suite"
          onChange={(e) => setName(e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-"))}
          onKeyDown={(e) => e.key === "Enter" && submit()} />
        <small>It starts with a production environment. You can add more later.</small>
      </label>
    </Dialog>
  );
}
