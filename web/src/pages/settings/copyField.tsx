import { Icon, useToast } from "../../ui";
import { copyText } from "../../clipboard";

export function CopyField({ label, value, hint }: { label: string; value: string; hint?: string }) {
  const toast = useToast();
  return (
    <label className="field"><span>{label}</span>
      <div className="row" style={{ gap: 8 }}>
        <input className="input mono" readOnly value={value} style={{ flex: 1 }} onFocus={(e) => e.target.select()} />
        <button type="button" className="btn" style={{ flex: "0 0 auto" }} title="Copy" aria-label={`Copy ${label}`}
          onClick={() => copyText(value).then(() => toast({ title: "Copied", body: value }))}>
          <Icon name="copy" size={14} />
        </button>
      </div>
      {hint && <small>{hint}</small>}
    </label>
  );
}
