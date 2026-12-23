// While Passify replaces itself the panel shows one dark screen that says
// "Updating…" instead of disconnect toasts and half-failed views. It waits
// for a passifyd that started after the update was sent, then reloads the
// page so the new version's panel loads too.
import type { VersionNote } from "./api";
import { VersionNotes } from "./notes";
import { useEffect, useSyncExternalStore } from "react";

const KEY = "passify.updating";
const GIVE_UP_MS = 5 * 60_000;

type Pending = { since: string; at: number; notes?: VersionNote[] } | null;

let pending: Pending = read();
const subs = new Set<() => void>();

function read(): Pending {
  try {
    const p = JSON.parse(sessionStorage.getItem(KEY) || "null");
    // A reload during the update keeps the screen; a stale marker doesn't.
    return p && Date.now() - p.at < GIVE_UP_MS ? p : null;
  } catch {
    return null;
  }
}

function set(p: Pending) {
  pending = p;
  try {
    if (p) sessionStorage.setItem(KEY, JSON.stringify(p));
    else sessionStorage.removeItem(KEY);
  } catch { /* private mode */ }
  subs.forEach((f) => f());
}

// startUpdating covers the panel until a passifyd that started after
// `since` (the old process's startedAt) answers. The notes, when there are
// any, are something to read meanwhile.
export function startUpdating(since: string, notes?: VersionNote[]) {
  set({ since, at: Date.now(), notes });
}

export function isUpdating() {
  return pending !== null;
}

// back asks the server whether the new process is up. Anything but a
// network error or a proxy's 5xx means passifyd answers; a 401 still means
// it's up (the reload shows the sign-in screen).
async function back(since: string): Promise<boolean> {
  try {
    const r = await fetch("/api/v1/system", { cache: "no-store", credentials: "same-origin" });
    if (r.status >= 500) return false;
    if (!r.ok) return true;
    const info = await r.json();
    return info.startedAt !== since;
  } catch {
    return false;
  }
}

export function UpdatingScreen() {
  const p = useSyncExternalStore((f) => { subs.add(f); return () => subs.delete(f); }, () => pending);
  useEffect(() => {
    if (!p) return;
    let alive = true;
    const tick = async () => {
      if (!alive) return;
      if (await back(p.since)) {
        set(null);
        window.location.reload();
        return;
      }
      if (Date.now() - p.at > GIVE_UP_MS) {
        // Something went wrong; show whatever the panel can load.
        set(null);
        window.location.reload();
        return;
      }
      setTimeout(tick, 1000);
    };
    const t = setTimeout(tick, 1200);
    return () => { alive = false; clearTimeout(t); };
  }, [p]);
  if (!p) return null;
  return (
    <div className="updating-screen" role="alertdialog" aria-live="polite" aria-label="Updating">
      <span className="updating-spinner" />
      <div>Updating…</div>
      {!!p.notes?.length && <div className="updating-notes"><VersionNotes versions={p.notes} /></div>}
    </div>
  );
}
