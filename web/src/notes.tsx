// What Passify's versions changed: shown before an update, while it installs,
// once afterwards, and as a list of all versions.
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type VersionNote } from "./api";
import { Dialog } from "./ui";

const OPEN = 3;

// VersionNotes lists versions newest first. The first few are open; the
// others show their number and open with a click.
export function VersionNotes({ versions, current }: { versions: VersionNote[]; current?: string }) {
  const day = (v: VersionNote) => v.date || v.publishedAt?.slice(0, 10);
  return (
    <div className="versions">
      {versions.map((v, i) => (
        <details key={v.version} open={i < OPEN}>
          <summary>
            <b>{v.version}</b>
            {v.version === current && <span className="pill ok">Installed</span>}
            {day(v) && <span className="muted">{new Date(day(v)! + "T12:00:00").toLocaleDateString([], { day: "numeric", month: "long", year: "numeric" })}</span>}
          </summary>
          {v.notes.trim() ? <Notes md={v.notes} /> : <div className="muted update-notes-body">No notes were written for this version.</div>}
        </details>
      ))}
    </div>
  );
}

// WhatsNew greets each person once after an update with what changed since
// they last looked.
export function WhatsNew() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["whats-new"], queryFn: api.whatsNew, staleTime: Infinity, refetchOnWindowFocus: false, meta: { quiet: true } });
  const v = q.data;
  if (!v?.versions.length) return null;
  const close = () => {
    qc.setQueryData(["whats-new"], { ...v, versions: [] });
    // If this doesn't get through they are shown again, which is no harm.
    api.whatsNewSeen().catch(() => {});
  };
  return (
    <Dialog title={`What's new in Passify ${v.versions[0].version}`} onClose={close} footer={
      <>
        <Link to="/update/versions" className="btn" onClick={close}>All versions</Link>
        <button type="button" className="btn primary ro-keep" onClick={close}>Got it</button>
      </>
    }>
      <div className="news"><VersionNotes versions={v.versions} /></div>
    </Dialog>
  );
}

// Notes renders a release body: headings, bullets and paragraphs, with
// `code`, **bold** and [links](…). Everything is text; no HTML is injected.
function Notes({ md }: { md: string }) {
  const blocks: ReactNode[] = [];
  let list: string[] = [];
  let para: string[] = [];
  const flush = () => {
    if (list.length) blocks.push(<ul key={blocks.length}>{list.map((x, k) => <li key={k}>{inline(x)}</li>)}</ul>);
    if (para.length) blocks.push(<p key={blocks.length}>{inline(para.join(" "))}</p>);
    list = []; para = [];
  };
  for (const raw of md.replace(/\r/g, "").split("\n")) {
    const line = raw.trim();
    const h = /^#{1,6}\s+(.*)$/.exec(line);
    const li = /^[-*+]\s+(.*)$/.exec(line);
    if (!line) flush();
    else if (h) { flush(); blocks.push(<div key={blocks.length} className="update-notes-h">{inline(h[1])}</div>); }
    else if (li) { if (para.length) flush(); list.push(li[1]); }
    else if (list.length && /^\s{2,}/.test(raw)) list[list.length - 1] += " " + line;
    else { if (list.length) flush(); para.push(line); }
  }
  flush();
  return <div className="update-notes-body">{blocks}</div>;
}

function inline(s: string): ReactNode {
  const out: ReactNode[] = [];
  const re = /`([^`]+)`|\*\*([^*]+)\*\*|\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(s))) {
    if (m.index > last) out.push(s.slice(last, m.index));
    if (m[1]) out.push(<code key={m.index}>{m[1]}</code>);
    else if (m[2]) out.push(<b key={m.index}>{m[2]}</b>);
    else out.push(<a key={m.index} href={m[4]} target="_blank" rel="noreferrer">{m[3]}</a>);
    last = re.lastIndex;
  }
  if (last < s.length) out.push(s.slice(last));
  return <Fragment>{out}</Fragment>;
}
