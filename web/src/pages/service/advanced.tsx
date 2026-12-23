import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { useFileLock } from "../../stack";
import { api, type Service } from "../../api";
import { ActionButton, describeError, useConfirm, useToast } from "../../ui";
import { toDraft, fromDraft, type Edit } from "./draft";

export function AdvancedTab({ s, e, lock }: { s: Service; e: Edit; lock: ReturnType<typeof useFileLock> }) {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, maxWidth: 860 }}>
      <fieldset className="lock-set" disabled={!!lock} style={{ display: "flex", flexDirection: "column", gap: 16 }}>
        <RenameCard s={s} />
        <JsonCard e={e} />
      </fieldset>
      {/* A service the file doesn't name can still be deleted; one it names leaves the file first. */}
      <fieldset className="lock-set" disabled={!!lock?.named}>
        <DangerZone s={s} />
      </fieldset>
    </div>
  );
}

// JsonCard edits the whole draft as JSON: everything an agent can set.
function JsonCard({ e }: { e: Edit }) {
  const spec = fromDraft(e.draft);
  const [text, setText] = useState(() => JSON.stringify(spec, null, 2));
  const [bad, setBad] = useState(false);
  const focused = useRef(false);
  const specText = JSON.stringify(spec, null, 2);
  useEffect(() => { if (!focused.current) { setText(specText); setBad(false); } }, [specText]);
  return (
    <details className="card card-pad">
      <summary style={{ cursor: "pointer", fontWeight: 600 }}>Full settings as JSON</summary>
      <div className="muted" style={{ fontSize: 12 }}>Everything an agent can set, including what the forms don't show. Edits here join the same draft.</div>
      <textarea className="textarea mono" rows={20} value={text} spellCheck={false} aria-label="Settings as JSON"
        onFocus={() => (focused.current = true)} onBlur={() => { focused.current = false; if (!bad) setText(specText); }}
        onChange={(ev) => {
          setText(ev.target.value);
          try {
            const next = toDraft(JSON.parse(ev.target.value));
            // A list or text in the wrong place fails here, not while drawing the page.
            if (fromDraft(next).kind !== spec.kind) throw new Error("not this service's settings");
            e.set(() => next);
            setBad(false);
          } catch { setBad(true); }
        }} />
      {bad && <div className="error-box"><b>Not valid JSON yet.</b> The draft keeps the last valid version.</div>}
    </details>
  );
}

// Renaming moves the container name and the network alias (what
// ${{name.host}} resolves to), so a deployed service is redeployed under it.
function RenameCard({ s }: { s: Service }) {
  const [name, setName] = useState(s.name);
  const [err, setErr] = useState("");
  const ask = useConfirm();
  const toast = useToast();
  const nav = useNavigate();
  const qc = useQueryClient();
  useEffect(() => setName(s.name), [s.name]);
  const valid = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(name);
  if (s.kind === "compose") {
    return (
      <div className="card card-pad">
        <div className="card-title">Name</div>
        <div className="muted" style={{ fontSize: 13 }}>A compose service can't be renamed: its stack and volumes are named after <b>{s.name}</b>. To change it, create a new service with the same compose file, then delete this one.</div>
      </div>
    );
  }
  const rename = async () => {
    setErr("");
    const ok = await ask({
      title: `Rename ${s.name} to ${name}?`, confirmLabel: "Rename", busyLabel: "Renaming",
      body: <>
        Its address in this environment becomes <code>{name}</code> (<code>{`\${{${name}.host}}`}</code>), and its page moves to the new name.
        {s.deployedRevision > 0 && <> It's redeployed under the new name, switching over once the new container is healthy. Domains don't change.</>}
      </>,
      run: async () => {
        await api.renameService(s.id, name);
        await qc.invalidateQueries({ queryKey: ["services"] });
        await qc.invalidateQueries({ queryKey: ["project"] });
      },
    }).catch((e: unknown) => { setErr(describeError(e).title); return false; });
    if (ok) {
      toast({ title: `Renamed to ${name}` });
      nav(`/p/${s.project}/${s.environment}/${name}`, { replace: true });
    }
  };
  return (
    <div className="card card-pad">
      <div className="card-title">Name</div>
      <div className="muted" style={{ fontSize: 13 }}>Other services reach it by this name. Passify won't rename it while another service uses <code>{`\${{${s.name}.…}}`}</code>.</div>
      <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
        <label className="field" style={{ flex: "1 1 220px" }}><span>Service name</span>
          <input className="input mono" value={name} onChange={(ev) => setName(ev.target.value.trim())} aria-invalid={!valid} />
          {!valid && <small>Lowercase letters, digits and dashes.</small>}</label>
        <div><button type="button" className="btn sm" disabled={!valid || name === s.name} onClick={rename}>Rename</button></div>
      </div>
      {err && <div className="error-box">{err}</div>}
    </div>
  );
}

// KeptData says where the data of a deleted service stays. Everything but a
// compose stack's volumes belongs to the one service, not to its name.
function KeptData({ s }: { s: Service }) {
  if (s.kind === "compose") return <>Its volumes are kept, so a compose service with the same name gets its data back.</>;
  const where = s.spec?.bucket?.shared
    ? <>Its files stay on the shared storage server, in the bucket <code>{s.spec.bucket.name}</code>, which nothing can open any more. You can delete them later under Settings → Servers &amp; updates.</>
    : s.spec?.database?.shared
    ? <>Its database <code>{s.spec.database.database}</code> stays on the shared Postgres server (the container <code>passify-postgres</code>), with its login closed.</>
    : <>Its data stays on the server, in Docker volumes whose names start with <code>pfy_{s.id}_</code>.</>;
  return <>{where} <b>A new service with the same name starts empty.</b></>;
}

function DangerZone({ s }: { s: Service }) {
  const [purge, setPurge] = useState(false);
  const nav = useNavigate();
  const shared = !!(s.spec?.database?.shared || s.spec?.bucket?.shared);
  const hasData = (s.spec?.volumes ?? []).some((v) => v.name) || s.kind === "database" || s.kind === "compose" || s.kind === "bucket";
  const data = !shared ? "volumes" : s.kind === "bucket" ? "files" : "database";
  const away = s.status.state === "unreachable";
  return (
    <div className="card card-pad" style={{ borderColor: "var(--bad-line)" }}>
      <div className="card-title">Delete service</div>
      <div className="muted" style={{ fontSize: 13 }}>
        Removes its containers and routes. {hasData && <>Its {data} {data === "database" ? "is" : "are"} kept unless you choose otherwise.</>}
      </div>
      {hasData && (
        <label className="check">
          <input type="checkbox" checked={purge} onChange={(ev) => setPurge(ev.target.checked)} />
          Also delete its {data} (cannot be undone)
        </label>
      )}
      <div>
        <ActionButton label={`Delete ${s.name}`} busyLabel="Deleting" kind="delete" variant="danger sm" service={s}
          confirm={{
            title: `Delete ${s.name}${purge ? " and its data" : ""}?`, danger: true,
            body: away
              ? <>Its server can't be reached. The service goes now; its containers{purge ? <> and <b>volumes</b></> : ""} are removed when the server answers again.</>
              : purge
              ? <>{shared ? <>Its routes and its <b>{data}</b></> : <>Its containers, routes and <b>volumes</b></>} are removed. The data cannot be recovered.</>
              : <>Its {shared ? "" : "containers and "}routes are removed. {hasData && <KeptData s={s} />}</>,
          }}
          run={() => api.deleteService(s.id, purge, away)}
          onStarted={() => nav(`/p/${s.project}/${s.environment}`)} />
      </div>
    </div>
  );
}
