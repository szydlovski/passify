import { NavLink, Outlet, useLocation } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { useLiveEvents } from "./live";
import { Icon } from "./ui";

const views = [
  { to: "/", label: "Overview", icon: "overview", end: true },
  { to: "/projects", label: "Projects", icon: "projects" },
  { to: "/deployments", label: "Deployments", icon: "deployments" },
  { to: "/domains", label: "Domains", icon: "domains" },
  { to: "/databases", label: "Databases", icon: "databases" },
  { to: "/backups", label: "Backups", icon: "backups" },
  { to: "/agents", label: "Agents", icon: "agents" },
];

export function Shell() {
  const conn = useLiveEvents();
  const qc = useQueryClient();
  const loc = useLocation();
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const routes = useQuery({ queryKey: ["routes"], queryFn: api.routes });
  const release = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000, retry: false });
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, refetchInterval: 30_000 });

  const svcs = services.data ?? [];
  const live = svcs.filter((s) => s.activeOperationId).length;
  const counts: Record<string, { text: string; live?: boolean } | undefined> = {
    "/projects": projects.data ? { text: String(projects.data.length) } : undefined,
    "/deployments": live ? { text: `${live} live`, live: true } : undefined,
    "/domains": routes.data ? { text: String(new Set(routes.data.map((r) => r.host)).size) } : undefined,
    "/databases": { text: String(svcs.filter((s) => s.kind === "postgres").length) },
  };
  // The project tree lives under Projects, so keep that view lit inside it.
  const inProject = loc.pathname.startsWith("/p/");

  return (
    <div className="shell">
      <aside className="sidebar">
        <NavLink to="/" className="brand">
          <span className="brand-mark">P</span>
          Passify
        </NavLink>

        <nav className="nav" aria-label="Views">
          {views.map((v) => {
            const c = counts[v.to];
            return (
              <NavLink
                key={v.to}
                to={v.to}
                end={v.end}
                className={({ isActive }) => "nav-item" + (isActive || (inProject && v.to === "/projects") ? " active" : "")}
              >
                <Icon name={v.icon} />
                <span>{v.label}</span>
                {c && <span className={"count" + (c.live ? " live" : "")}>{c.text}</span>}
              </NavLink>
            );
          })}
        </nav>

        <nav className="nav" aria-label="Servers">
          <div className="nav-label">Servers</div>
          {(servers.data ?? []).map((s) => {
            const pct = s.containers ? Math.round((s.containersRunning / s.containers) * 100) : 0;
            return (
              <NavLink key={s.id} to={`/servers/${s.id}`} className={({ isActive }) => "server-item" + (isActive ? " active" : "")}>
                <span style={{ display: "flex", justifyContent: "space-between", gap: 8 }}>
                  <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{s.name}</span>
                  <span style={{ color: s.status === "online" ? "var(--ok)" : "var(--bad)", fontSize: 12 }} aria-label={s.status}>●</span>
                </span>
                <span className="meter" title={`${s.containersRunning} of ${s.containers} containers running`}>
                  <span style={{ width: pct + "%" }} />
                </span>
              </NavLink>
            );
          })}
        </nav>

        <nav className="nav" style={{ marginTop: "auto" }} aria-label="Settings">
          {release.data?.available && servers.data?.[0] && (
            <NavLink to={`/servers/${servers.data[0].id}`} className="nav-item update-item" title={`Passify ${release.data.latest} is available`}>
              <Icon name="download" />
              <span>Update to {release.data.latest}</span>
            </NavLink>
          )}
          <NavLink to="/settings" className={({ isActive }) => "nav-item" + (isActive || loc.pathname.startsWith("/settings") ? " active" : "")}>
            <Icon name="settings" />
            <span>Settings</span>
          </NavLink>
          <button type="button" className="nav-item" style={{ background: "none", border: 0, width: "100%", cursor: "pointer", font: "inherit" }}
            onClick={async () => {
              await api.logout().catch(() => {});
              qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "session" });
              qc.invalidateQueries({ queryKey: ["session"] });
            }}>
            <Icon name="logout" />
            <span>Sign out</span>
          </button>
        </nav>
        <div style={{ padding: "0 10px", fontSize: 12 }} className="faint">
          <span style={{ color: conn === "live" ? "var(--ok)" : conn === "offline" ? "var(--bad)" : "var(--warn)" }}>●</span>{" "}
          {conn === "live" ? "Live" : conn === "offline" ? "Reconnecting…" : "Connecting…"}
        </div>
      </aside>
      <main className="main">
        <Outlet />
      </main>
    </div>
  );
}
