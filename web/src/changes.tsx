import type { Change } from "./api";

// ChangeList renders a spec diff, one line per change.
export function ChangeList({ changes, compact }: { changes: Change[]; compact?: boolean }) {
  return (
    <div className={"diff" + (compact ? " compact" : "")}>
      {changes.map((c) => (
        <div key={c.path}>
          {c.path}{" "}
          {c.op === "add" ? <span className="to">+ {c.to}</span> : c.op === "remove" ? <span className="from">− {c.from}</span> :
            <><span className="from">{c.from}</span> → <span className="to">{c.to}</span></>}
        </div>
      ))}
    </div>
  );
}
