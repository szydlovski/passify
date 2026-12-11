import { useMemo, useRef, useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type GitHubRepo } from "./api";
import { ago } from "./ui";

// RepoPicker is a searchable combobox over the repositories the GitHub App
// can read. Typing anything else is fine too: any public owner/repo works.
export function RepoPicker({ value, onChange, onPick, onLeave }: {
  value: string;
  onChange: (v: string) => void;
  onPick: (r: GitHubRepo) => void;
  onLeave?: () => void;
}) {
  const gh = useQuery({ queryKey: ["github"], queryFn: api.github }).data;
  const ready = !!gh?.connected && gh.installations.length > 0;
  const repos = useQuery({ queryKey: ["github", "repos"], queryFn: api.githubRepos, enabled: ready, staleTime: 60_000 });
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  const list = useRef<HTMLDivElement>(null);

  const matches = useMemo(() => {
    const terms = value.toLowerCase().split(/[\s/]+/).filter(Boolean);
    const all = repos.data ?? [];
    const hit = terms.length ? all.filter((r) => terms.every((t) => r.fullName.toLowerCase().includes(t))) : all;
    // Names that start with what was typed first, then most recently pushed.
    const q = value.toLowerCase();
    return [...hit].sort((a, b) => {
      const an = a.fullName.toLowerCase(), bn = b.fullName.toLowerCase();
      const as = an.split("/")[1]?.startsWith(q) || an.startsWith(q) ? 0 : 1;
      const bs = bn.split("/")[1]?.startsWith(q) || bn.startsWith(q) ? 0 : 1;
      return as - bs || b.pushedAt.localeCompare(a.pushedAt);
    }).slice(0, 50);
  }, [repos.data, value]);

  const pick = (r: GitHubRepo) => {
    onPick(r);
    setOpen(false);
  };

  const onKey = (e: React.KeyboardEvent) => {
    if (!ready) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setOpen(true);
      const n = Math.max(matches.length, 1);
      const next = (active + (e.key === "ArrowDown" ? 1 : -1) + n) % n;
      setActive(next);
      list.current?.children[next]?.scrollIntoView({ block: "nearest" });
    } else if (e.key === "Enter" && open && matches[active]) {
      e.preventDefault();
      pick(matches[active]);
    } else if (e.key === "Escape" && open) {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
    }
  };

  const listId = "repo-options";
  return (
    <div className="combo">
      <input className="input" value={value} placeholder={ready ? "Search your repositories" : "owner/repo"} autoComplete="off"
        role="combobox" aria-expanded={open && ready} aria-controls={listId} aria-autocomplete="list"
        aria-activedescendant={open && matches[active] ? `repo-${active}` : undefined}
        onChange={(e) => { onChange(e.target.value); setOpen(true); setActive(0); }}
        onFocus={() => setOpen(true)}
        onBlur={() => { setOpen(false); onLeave?.(); }}
        onKeyDown={onKey} />
      {open && ready && (
        <div className="combo-list" role="listbox" id={listId} ref={list}>
          {repos.isLoading && <div className="combo-empty"><span className="spinner" /> Loading repositories…</div>}
          {repos.error && <div className="combo-empty" style={{ color: "var(--bad)" }}>Could not load repositories from GitHub.</div>}
          {repos.data && matches.length === 0 && (
            <div className="combo-empty">No repository matches “{value}”. Public repositories can still be typed in full.</div>
          )}
          {matches.map((r, i) => {
            const [owner, name] = r.fullName.split("/");
            return (
              <div key={r.fullName} id={`repo-${i}`} role="option" aria-selected={i === active}
                className={"combo-item" + (i === active ? " on" : "")}
                onMouseDown={(e) => { e.preventDefault(); pick(r); }}
                onMouseEnter={() => setActive(i)}>
                <span><span className="muted">{owner}/</span><b>{name}</b></span>
                <span className="combo-meta">
                  {r.private ? <span className="pill idle" style={{ height: 20 }}>private</span> : <span className="faint">public</span>}
                  <span className="faint">{ago(r.pushedAt)}</span>
                </span>
              </div>
            );
          })}
        </div>
      )}
      <small className="muted" style={{ display: "flex", gap: 8, marginTop: 6, fontSize: 12 }}>
        {!gh ? null : ready ? (
          <>
            {repos.data ? `${repos.data.length} repositories from GitHub` : "Loading…"}
            <button type="button" className="link-btn" onClick={() => repos.refetch()} disabled={repos.isFetching}>
              {repos.isFetching ? "Refreshing…" : "Refresh"}
            </button>
          </>
        ) : (
          <span>Public repositories only. <Link to="/settings/integrations">Connect GitHub</Link> to deploy private ones.</span>
        )}
      </small>
    </div>
  );
}
