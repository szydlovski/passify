import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type Service, type TransferBody } from "./api";
import { describeError, Sheet, useToast } from "./ui";

// VarTransferSheet copies, moves or promotes a service's saved variables
// without showing their values: the server copies sealed values directly.

type Mode = "promote" | "copy" | "move";

export function VarTransferSheet({ s, onClose }: { s: Service; onClose: () => void }) {
  const qc = useQueryClient();
  const toast = useToast();
  const proj = useQuery({ queryKey: ["project", s.project], queryFn: () => api.project(s.project) });
  const names = Object.keys(s.spec?.env ?? {}).sort();
  const isRef = (n: string) => /^\$\{\{env\.[A-Za-z_]\w*\}\}$/.test(s.spec?.env?.[n] ?? "");
  const [picked, setPicked] = useState<string[]>([]);
  const [mode, setMode] = useState<Mode>("promote");
  const [to, setTo] = useState("");
  const [overwrite, setOverwrite] = useState(false);
  const [busy, setBusy] = useState(false);
  const others = (proj.data?.services ?? []).filter((x) => x.id !== s.id);
  const ready = picked.length > 0 && (mode === "promote" || to);

  const go = async () => {
    setBusy(true);
    try {
      const [environment, service] = to.split("/");
      const body: TransferBody = mode === "promote"
        ? { mode, from: { environment: s.environment, service: s.name }, to: { environment: s.environment }, names: picked, overwrite }
        : { mode, from: { environment: s.environment, service: s.name }, to: { environment, service }, names: picked, overwrite };
      const res = await api.transferVars(s.project, body);
      const skipped = Object.entries(res.result.skipped ?? {});
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["service"] }),
        qc.invalidateQueries({ queryKey: ["envvars", s.project] }),
        qc.invalidateQueries({ queryKey: ["project", s.project] }),
      ]);
      const where = mode === "promote" ? `shared variables of ${s.environment}` : to.replace("/", " / ");
      if (res.result.done.length) {
        toast({ title: `${mode === "promote" ? "Promoted" : mode === "copy" ? "Copied" : "Moved"} ${res.result.done.join(", ")}`,
          body: `To the ${where}. Takes effect on the next deploy${mode === "copy" ? " of the target" : ""}.` + (skipped.length ? ` Skipped: ${skipped.map(([k, v]) => `${k} (${v})`).join("; ")}` : "") });
        onClose();
      } else {
        toast({ title: "Nothing changed", body: skipped.map(([k, v]) => `${k}: ${v}`).join("; "), bad: true });
      }
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet title="Copy, move or promote" onClose={onClose} footer={<>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" disabled={!ready || busy} onClick={go}>
        {busy ? "Working…" : mode === "promote" ? "Promote" : mode === "copy" ? "Copy" : "Move"}{picked.length ? ` ${picked.length}` : ""}
      </button>
    </>}>
      <div className="muted" style={{ fontSize: 13 }}>Values move on the server and are never shown. Saved variables only: save pending edits first.</div>
      <div className="sheet-section">
        <div className="sub-title" style={{ display: "flex", justifyContent: "space-between" }}>
          <span>Variables</span>
          <button type="button" className="link-btn" style={{ fontSize: 12 }} onClick={() => setPicked(picked.length ? [] : names.filter((n) => !isRef(n)))}>{picked.length ? "None" : "All"}</button>
        </div>
        {names.length === 0 && <div className="muted" style={{ fontSize: 13 }}>This service has no saved variables.</div>}
        {names.map((n) => (
          <label key={n} className="check" style={{ fontSize: 13 }}>
            <input type="checkbox" checked={picked.includes(n)} onChange={() => setPicked(picked.includes(n) ? picked.filter((x) => x !== n) : [...picked, n])} />
            <span className="mono">{n}</span>{isRef(n) && <span className="faint"> · already shared</span>}
          </label>
        ))}
      </div>
      <div className="sheet-section">
        <div className="preset-grid">
          {([["promote", "Promote", `Into ${s.environment}'s shared variables; this service keeps a reference`], ["copy", "Copy", "To another service; this one keeps its value"], ["move", "Move", "To another service; removed here"]] as const).map(([id, t, sub]) => (
            <button key={id} type="button" className={"choice sm" + (mode === id ? " on" : "")} onClick={() => setMode(id)}><b>{t}</b><span>{sub}</span></button>
          ))}
        </div>
        {mode !== "promote" && (
          <label className="field"><span>To</span>
            <select className="select" value={to} onChange={(e) => setTo(e.target.value)}>
              <option value="">Service…</option>
              {others.map((x) => <option key={x.id} value={`${x.environment}/${x.name}`}>{x.environment} / {x.name}</option>)}
            </select>
          </label>
        )}
        <label className="check" style={{ fontSize: 13 }}><input type="checkbox" checked={overwrite} onChange={(e) => setOverwrite(e.target.checked)} /> Replace values the target already has</label>
      </div>
    </Sheet>
  );
}
