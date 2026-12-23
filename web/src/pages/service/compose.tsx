import { useQuery } from "@tanstack/react-query";
import { api, type Service } from "../../api";
import { Icon, repoName } from "../../ui";
import type { Edit } from "./draft";
import { Skel, Waiting } from "../../loading";

export function ComposeTab({ s, e }: { s: Service; e: Edit }) {
  const file = useQuery({ queryKey: ["service", s.id, "compose", s.deployedRevision], queryFn: () => api.composeFile(s.id) });
  const hooks = useQuery({ queryKey: ["github"], queryFn: api.github }).data?.webhooks;
  const sp = s.spec!;
  const inline = e.draft.compose?.inline;
  const hostAccess = (
    <label className="check" title="Without this, a file that asks for privileged, cap_add, devices, a GPU, its own runtime or security profile, host network/pid/ipc or bind mounts outside its folder is refused.">
      <input type="checkbox" checked={!!e.draft.compose?.host} onChange={(ev) => e.set((d) => ({ ...d, compose: { ...d.compose, host: ev.target.checked || undefined } }))} />
      Allow host access: whoever can change this file becomes root on the server
    </label>
  );

  if (inline !== undefined) {
    return (
      <div className="card card-pad">
        <div className="card-head">
          <div className="card-title">docker-compose.yml</div>
          <span className="muted" style={{ fontSize: 12 }}>Entered in Passify · {inline.split("\n").length} lines</span>
        </div>
        <textarea className="textarea mono code" rows={Math.min(36, Math.max(12, inline.split("\n").length + 2))} value={inline}
          spellCheck={false} aria-label="Compose file" onChange={(ev) => e.set((d) => ({ ...d, compose: { ...d.compose, inline: ev.target.value } }))}
          onKeyDown={(ev) => {
            if (ev.key !== "Tab") return;
            ev.preventDefault();
            const t = ev.currentTarget, a = t.selectionStart, b = t.selectionEnd;
            const v = t.value.slice(0, a) + "  " + t.value.slice(b);
            e.set((d) => ({ ...d, compose: { ...d.compose, inline: v } }));
            requestAnimationFrame(() => { t.selectionStart = t.selectionEnd = a + 2; });
          }} />
        <div className="muted" style={{ fontSize: 12 }}>
          Passify adds its own network and labels when it deploys; you don't need to. Use <span className="mono">{"${NAME}"}</span> for values from Variables.
        </div>
        {hostAccess}
      </div>
    );
  }

  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title" style={{ display: "flex", gap: 8, alignItems: "center" }}><Icon name="lock" size={14} /> {sp.compose?.path}</div>
          <div className="muted mono" style={{ fontSize: 12 }}>
            {repoName(sp.git?.repo)}@{sp.git?.branch}{file.data?.commit ? ` · deployed commit ${file.data.commit}` : ""}
          </div>
        </div>
      </div>
      {file.data?.content ? (
        <pre className="diff code" style={{ maxHeight: 560, overflow: "auto", margin: 0, whiteSpace: "pre" }}>{file.data.content}</pre>
      ) : file.data === undefined && s.deployedRevision > 0 ? <Waiting q={file} what="the file" skel={<Skel h={120} />} /> : (
        <div className="muted" style={{ fontSize: 13 }}>Deploy once to fetch the file from the repository.</div>
      )}
      <div className="muted" style={{ fontSize: 12 }}>
        This file lives in the repository, so it is read-only here. Change it there and push{sp.autoDeploy && hooks ? ": Passify deploys it automatically" : ", then deploy"}.
      </div>
      {hostAccess}
    </div>
  );
}
