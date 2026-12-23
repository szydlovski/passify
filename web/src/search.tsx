import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { Icon, kindBadge } from "./ui";

// Global search (⌘K / Ctrl+K, or "/"): jump to any service, project, domain,
// server or settings section without walking the tree.
interface Hit { key: string; kind: string; title: string; sub?: string; to: string; words: string; badge?: string }

const PAGES: Omit<Hit, "key" | "kind">[] = [
  { title: "Overview", to: "/", words: "home dashboard attention" },
  { title: "Projects", to: "/projects", words: "new project" },
  { title: "Activity", to: "/activity", words: "deployments deploys operations failed history" },
  { title: "Backups", to: "/backups", words: "runs restore drills" },
  { title: "Settings · General", to: "/settings/general", words: "appearance name icon theme accent colors spacing" },
  { title: "Settings · Access", to: "/settings/access", words: "sign in password passkey sessions tokens agents mcp oauth" },
  { title: "Settings · Domains", to: "/settings/domains", words: "panel domain platform wildcard routes previews" },
  { title: "Settings · Network", to: "/settings/network", words: "address ip dns cloudflare tunnel tcp ports traffic analytics" },
  { title: "Settings · Backups", to: "/settings/backups", words: "storage s3 schedule key encryption recovery restore" },
  { title: "Settings · Integrations", to: "/settings/integrations", words: "github app logs history" },
  { title: "Settings · Alerts", to: "/settings/alerts", words: "email smtp webhook notifications" },
  { title: "What every version changed", to: "/update/versions", words: "release notes changelog whats new history versions" },
  { title: "Update Passify", to: "/update", words: "update upgrade version release new auto automatic install" },
  { title: "Settings · Servers & updates", to: "/settings/servers", words: "update version agents add server" },
];

export function useSearchShortcut(open: () => void) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      const typing = !!t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName));
      if ((e.key === "k" || e.key === "K") && (e.metaKey || e.ctrlKey)) { e.preventDefault(); open(); }
      else if (e.key === "/" && !typing && !e.metaKey && !e.ctrlKey && !e.altKey) { e.preventDefault(); open(); }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open]);
}

function score(h: Hit, terms: string[]): number {
  const title = h.title.toLowerCase();
  const all = (h.title + " " + (h.sub ?? "") + " " + h.words).toLowerCase();
  let s = 0;
  for (const t of terms) {
    if (!all.includes(t)) return 0;
    s += title.startsWith(t) ? 4 : title.includes(t) ? 2 : 1;
  }
  return s;
}

export function SearchPalette({ onClose }: { onClose: () => void }) {
  const nav = useNavigate();
  const [q, setQ] = useState("");
  const [sel, setSel] = useState(0);
  const listRef = useRef<HTMLDivElement>(null);
  const services = useQuery({ queryKey: ["services"], queryFn: api.services }).data ?? [];
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects }).data ?? [];
  const servers = useQuery({ queryKey: ["servers"], queryFn: api.servers }).data ?? [];
  const routes = useQuery({ queryKey: ["routes"], queryFn: api.routes, staleTime: 30_000 }).data ?? [];

  const hits = useMemo(() => {
    const out: Hit[] = [];
    for (const s of services) {
      out.push({ key: "s" + s.id, kind: "Service", title: s.name, sub: `${s.project} · ${s.environment}`, badge: kindBadge(s),
        to: `/p/${s.project}/${s.environment}/${s.name}`, words: s.kind });
    }
    for (const p of projects) out.push({ key: "p" + p.id, kind: "Project", title: p.name, to: `/p/${p.name}`, words: "project" });
    const seen = new Set<string>();
    for (const r of routes) {
      const s = services.find((x) => x.id === r.serviceId);
      if (!s || seen.has(r.host)) continue;
      seen.add(r.host);
      out.push({ key: "d" + r.host, kind: "Domain", title: r.host, sub: `${s.name} · ${s.project}/${s.environment}`,
        to: `/p/${s.project}/${s.environment}/${s.name}`, words: "domain" });
    }
    for (const s of servers) out.push({ key: "v" + s.id, kind: "Server", title: s.name, sub: s.hostname, to: `/servers/${s.id}`, words: "server" });
    PAGES.forEach((p, i) => out.push({ ...p, key: "g" + i, kind: "Page" }));
    return out;
  }, [services, projects, servers, routes]);

  const terms = q.toLowerCase().split(/\s+/).filter(Boolean);
  const shown = terms.length
    ? hits.map((h) => [h, score(h, terms)] as const).filter(([, s]) => s > 0).sort((a, b) => b[1] - a[1]).slice(0, 12).map(([h]) => h)
    : [...hits.filter((h) => h.kind === "Service").slice(0, 6), ...hits.filter((h) => h.kind === "Page").slice(0, 4)];

  useEffect(() => setSel(0), [q]);
  useEffect(() => {
    listRef.current?.querySelector<HTMLElement>(`[data-i="${sel}"]`)?.scrollIntoView({ block: "nearest" });
  }, [sel]);

  const go = (h?: Hit) => { if (!h) return; onClose(); nav(h.to); };
  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === "ArrowDown") { e.preventDefault(); setSel((i) => Math.min(i + 1, shown.length - 1)); }
    else if (e.key === "ArrowUp") { e.preventDefault(); setSel((i) => Math.max(i - 1, 0)); }
    else if (e.key === "Enter") { e.preventDefault(); go(shown[sel]); }
    else if (e.key === "Escape") { e.preventDefault(); onClose(); }
  };

  return (
    <div className="overlay palette-overlay" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog palette" role="dialog" aria-modal="true" aria-label="Search">
        <label className="palette-input">
          <Icon name="search" size={16} />
          <span className="sr-only">Search</span>
          <input autoFocus placeholder="Search services, projects, domains, settings" value={q} onChange={(e) => setQ(e.target.value)} onKeyDown={onKey}
            role="combobox" aria-expanded="true" aria-controls="palette-list" aria-activedescendant={shown[sel] ? `palette-${sel}` : undefined} />
          <kbd>Esc</kbd>
        </label>
        <div className="palette-list" id="palette-list" role="listbox" ref={listRef}>
          {shown.length === 0 && <div className="palette-empty muted">Nothing matches “{q}”.</div>}
          {shown.map((h, i) => (
            <button key={h.key} id={`palette-${i}`} data-i={i} type="button" role="option" aria-selected={i === sel}
              className={"palette-item" + (i === sel ? " on" : "")} onMouseMove={() => setSel(i)} onClick={() => go(h)}>
              <span className="palette-kind">{h.badge ?? h.kind}</span>
              <span className="palette-title">{h.title}</span>
              {h.sub && <span className="palette-sub">{h.sub}</span>}
            </button>
          ))}
        </div>
      </div>
    </div>
  );
}
