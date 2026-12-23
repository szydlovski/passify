import { useCallback, useEffect, useRef, useState } from "react";
import { NavLink, Outlet, useLocation } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { useLiveEvents } from "./live";
import { Icon, useReadOnly, useTableLabels } from "./ui";
import { drafts } from "./drafts";
import { AppearanceSync, InstanceMark, useAppearance } from "./appearance";
import { SearchPalette, useSearchShortcut } from "./search";
import { HealthBar } from "./loading";
import { WhatsNew } from "./notes";

// Five views; domains, agents and every set-once switch live in Settings.
const views = [
  { to: "/", label: "Overview", icon: "overview", end: true },
  { to: "/projects", label: "Projects", icon: "projects" },
  { to: "/activity", label: "Activity", icon: "activity" },
  { to: "/backups", label: "Backups", icon: "backups" },
  { to: "/drop", label: "Drop", icon: "drop" },
];

// The phone tab bar has the first four; Drop, servers and settings are in
// the drawer behind "More".
const tabs = ["/", "/projects", "/activity", "/backups"];

export function Shell() {
  const conn = useLiveEvents();
  const qc = useQueryClient();
  const loc = useLocation();
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const release = useQuery({ queryKey: ["release"], queryFn: () => api.release(), staleTime: 10 * 60_000, retry: false, meta: { quiet: true } });
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers, refetchInterval: 30_000 });

  const svcs = services.data ?? [];
  const live = svcs.filter((s) => s.activeOperationId).length;
  const counts: Record<string, { text: string; live?: boolean } | undefined> = {
    "/projects": projects.data ? { text: String(projects.data.length) } : undefined,
    "/activity": live ? { text: `${live} live`, live: true } : undefined,
  };
  // The project tree lives under Projects, so keep that view lit inside it.
  const inProject = loc.pathname.startsWith("/p/");

  // Phone drawer: closes itself on navigation and on Escape.
  const [drawer, setDrawer] = useState(false);
  useEffect(() => setDrawer(false), [loc.pathname]);
  useEffect(() => {
    if (!drawer) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setDrawer(false);
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [drawer]);

  const [searching, setSearching] = useState(false);
  const openSearch = useCallback(() => setSearching(true), []);
  useSearchShortcut(openSearch);
  const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

  // Read-only sign-ins: the body class hides buttons that change things
  // (styles.css), everywhere including dialogs; the API refuses them anyway.
  const readOnly = useReadOnly();
  useEffect(() => {
    document.body.classList.toggle("read-only", readOnly);
    return () => document.body.classList.remove("read-only");
  }, [readOnly]);
  const shownViews = readOnly ? views.filter((v) => v.to !== "/drop") : views;

  const mainRef = useRef<HTMLElement>(null);
  useTableLabels(mainRef);

  const current = views.find((v) => (v.end ? loc.pathname === v.to : loc.pathname.startsWith(v.to)))
    ?? (inProject ? views[1] : loc.pathname.startsWith("/settings") ? { label: "Settings" } : loc.pathname.startsWith("/servers") ? { label: "Server" } : undefined);
  const look = useAppearance();
  const connDot = <span style={{ color: conn === "live" ? "var(--ok)" : conn === "offline" ? "var(--bad)" : "var(--warn)" }}>●</span>;

  return (
    <div className={"shell" + (drawer ? " drawer-open" : "")}>
      <header className="mobile-bar">
        <NavLink to="/" className="brand" aria-label={look.name}>
          <InstanceMark size={26} />
        </NavLink>
        <span className="mobile-title">{current?.label ?? look.name}</span>
        <button type="button" className="icon-btn" aria-label="Search" onClick={openSearch}>
          <Icon name="search" size={18} />
        </button>
        <span className="mobile-conn" title={conn === "live" ? "Live" : conn === "offline" ? "Reconnecting" : "Connecting"}>{connDot}</span>
        <button type="button" className="icon-btn" aria-label="Menu" aria-expanded={drawer} onClick={() => setDrawer((d) => !d)}>
          <Icon name={drawer ? "close" : "menu"} size={20} />
        </button>
      </header>
      <div className="drawer-scrim" onClick={() => setDrawer(false)} aria-hidden="true" />
      <aside className="sidebar">
        <AppearanceSync title={current?.label} />
        <NavLink to="/" className="brand" title={look.name}>
          <InstanceMark />
          <span className="brand-name">{look.name}</span>
        </NavLink>

        <button type="button" className="search-btn" onClick={openSearch} aria-keyshortcuts="Control+K Meta+K">
          <Icon name="search" size={14} /><span>Search</span><kbd>{mac ? "⌘K" : "Ctrl K"}</kbd>
        </button>

        <nav className="nav" aria-label="Views">
          {shownViews.map((v) => {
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
                  <span style={{ color: s.status === "online" ? "var(--ok)" : s.status === "waiting" ? "var(--faint)" : "var(--bad)", fontSize: 12 }} aria-label={s.status}>●</span>
                </span>
                <span className="meter" title={`${s.containersRunning} of ${s.containers} containers running`}>
                  <span style={{ width: pct + "%" }} />
                </span>
              </NavLink>
            );
          })}
        </nav>

        <nav className="nav" style={{ marginTop: "auto" }} aria-label="Settings">
          {release.data?.available && !readOnly && (
            <NavLink to="/update" className="nav-item update-item" title={`Passify ${release.data.latest} is available`}>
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
              drafts.clear();
              qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "session" });
              qc.invalidateQueries({ queryKey: ["session"] });
            }}>
            <Icon name="logout" />
            <span>Sign out</span>
          </button>
        </nav>
        <div style={{ padding: "0 10px", fontSize: 12 }} className="faint">
          {connDot}{" "}
          {conn === "live" ? "Live" : conn === "offline" ? "Reconnecting…" : "Connecting…"}
        </div>
      </aside>
      <main className="main" ref={mainRef}>
        {readOnly && (
          <div className="ro-banner" role="status">
            <Icon name="lock" size={14} /> Read-only access: you can look around, but changes are turned off.
          </div>
        )}
        <HealthBar conn={conn} />
        <Outlet />
        <WhatsNew />
        {searching && <SearchPalette onClose={() => setSearching(false)} />}
      </main>
      <nav className="tabbar" aria-label="Views">
        {tabs.map((to) => {
          const v = views.find((x) => x.to === to)!;
          return (
            <NavLink key={to} to={to} end={v.end}
              className={({ isActive }) => "tab" + (isActive || (inProject && to === "/projects") ? " active" : "")}>
              <Icon name={v.icon} size={20} />
              <span>{v.label}</span>
            </NavLink>
          );
        })}
        <button type="button" className={"tab" + (drawer ? " active" : "")} onClick={() => setDrawer((d) => !d)} aria-expanded={drawer}>
          <Icon name="more" size={20} />
          <span>More</span>
        </button>
      </nav>
    </div>
  );
}
