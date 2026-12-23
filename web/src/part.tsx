// Parts of the panel that load only when they are opened, so the first page
// comes up sooner. A part shows its skeleton while it loads, and says what to
// do when it can't: usually Passify was updated while this tab was open.
import { lazy, Suspense, useEffect, type ComponentType, type ReactNode } from "react";
import { SkelPage } from "./loading";

const ahead: (() => Promise<unknown>)[] = [];

// loadPartsWhenIdle fetches the parts one by one after the first page is up,
// so opening them later doesn't wait, not even while Passify restarts.
export function loadPartsWhenIdle() {
  const next = () => {
    const load = ahead.shift();
    if (!load) return;
    fetching = true;
    load().catch(() => {}).finally(() => { fetching = false; idle(next); });
  };
  const idle = (f: () => void) => ("requestIdleCallback" in window ? requestIdleCallback(f, { timeout: 5000 }) : setTimeout(f, 500));
  window.addEventListener("load", () => setTimeout(() => idle(next), 1500));
}
let fetching = false;

// part loads one exported component from its own file:
//   const Settings = part(() => import("./pages/settings"), "Settings");
export function part<K extends string, M extends Record<K, ComponentType<any>>>(load: () => Promise<M>, name: K, fallback: ReactNode = <SkelPage />) {
  ahead.push(load);
  const Inner = lazy(async (): Promise<{ default: ComponentType<any> }> => {
    const m = await load().catch(() => undefined);
    return { default: m?.[name] ?? LoadFailed };
  });
  return function Part(props: React.ComponentProps<M[K]>) {
    return <Suspense fallback={fallback}><Inner {...props} /></Suspense>;
  };
}

function LoadFailed() {
  return (
    <div className="error-box load-error" role="alert">
      <div><b>Couldn't load this part of the panel. </b>Passify may have been updated since you opened this page. Reloading fixes that.</div>
      <button type="button" className="btn sm ro-keep" onClick={() => window.location.reload()}>Reload</button>
    </div>
  );
}

// Forms on screen with edits that aren't saved: the panel never reloads by
// itself over them.
const unsaved = new Set<object>();
export function useUnsaved(dirty: boolean) {
  useEffect(() => {
    if (!dirty) return;
    const me = {};
    unsaved.add(me);
    return () => void unsaved.delete(me);
  }, [dirty]);
}

// After an update this tab may ask for a part that the new version no longer
// has: load the new panel, once.
export function reloadOnMissingPart() {
  window.addEventListener("vite:preloadError", () => {
    const key = "passify.reloaded";
    try {
      // Only what someone asked to see is worth a reload.
      if (fetching || unsaved.size || Date.now() - Number(sessionStorage.getItem(key) ?? 0) < 30_000) return;
      sessionStorage.setItem(key, String(Date.now()));
    } catch { return; }
    window.location.reload();
  });
}
