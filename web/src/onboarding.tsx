import { useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";

const hiddenKey = "passify.onboarding.hidden";
export const keySavedKey = "passify.keySaved";

// Marks the backup key as copied off the server, for the first-run checklist.
export function markKeySaved() {
  localStorage.setItem(keySavedKey, "1");
}

// GetStarted is the first-run checklist on Overview. It stays until every step is done or it is hidden.
export function GetStarted() {
  const [hidden, setHidden] = useState(() => localStorage.getItem(hiddenKey) === "1");
  const github = useQuery({ queryKey: ["github"], queryFn: api.github, enabled: !hidden });
  const backups = useQuery({ queryKey: ["backups"], queryFn: api.backups, enabled: !hidden });
  const storage = useQuery({ queryKey: ["storage"], queryFn: api.storage, enabled: !hidden });
  const services = useQuery({ queryKey: ["services"], queryFn: api.services, enabled: !hidden });
  if (hidden || !github.data || !backups.data || !storage.data || !services.data) return null;

  const steps = [
    {
      title: "Connect GitHub",
      desc: "Deploy from your repositories and redeploy on push.",
      done: github.data.connected,
      to: "/settings/integrations",
      action: "Connect",
    },
    {
      title: "Add backup storage",
      desc: "An S3-compatible bucket, so backups leave this server.",
      done: storage.data.locations.length > 0 && !!backups.data.system.storage,
      to: storage.data.locations.length > 0 ? "/backups" : "/settings/integrations",
      action: storage.data.locations.length > 0 ? "Use it for backups" : "Add storage",
    },
    {
      title: "Save the backup key",
      desc: "Backups can't be opened without it. Keep it in your password manager.",
      done: localStorage.getItem(keySavedKey) === "1",
      to: "/backups",
      action: "Show key",
    },
    {
      title: "Deploy your first service",
      desc: "From a repository, an image or a database engine.",
      done: services.data.some((s) => s.deployedRevision > 0),
      to: "/projects",
      action: "Open projects",
    },
  ];
  const left = steps.filter((s) => !s.done).length;
  if (left === 0) return null;
  const hide = () => {
    localStorage.setItem(hiddenKey, "1");
    setHidden(true);
  };

  return (
    <div className="card card-pad" style={{ marginBottom: 16 }}>
      <div className="card-head">
        <div>
          <div className="card-title">Get started</div>
          <div className="muted" style={{ fontSize: 13 }}>{steps.length - left} of {steps.length} done</div>
        </div>
        <button type="button" className="btn sm" onClick={hide}>Hide</button>
      </div>
      <div className="onboard-steps">
        {steps.map((s, i) => (
          <div key={s.title} className={`onboard-step${s.done ? " done" : ""}`}>
            <span className="onboard-mark">{s.done ? "✓" : i + 1}</span>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div style={{ fontWeight: 600 }}>{s.title}</div>
              <div className="muted" style={{ fontSize: 13 }}>{s.desc}</div>
            </div>
            {!s.done && <Link to={s.to} className="btn sm">{s.action} →</Link>}
          </div>
        ))}
      </div>
    </div>
  );
}
