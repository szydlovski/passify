import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { api, type Appearance, type AppearanceInput } from "./api";
import { accentPresets, dataURLBase64, imageIcon, InstanceMark, letterIcon, setPreview, textOn, useAppearance } from "./appearance";
import { BrandMark, describeError, useToast } from "./ui";

// Settings → Appearance: what this instance is called, its icon, and how
// the panel looks. Edits preview on the whole panel until saved.

const themes = [
  { id: "graphite", label: "Graphite", sub: "Dark, the Passify default" },
  { id: "paper", label: "Paper", sub: "Light, for daylight and big screens" },
] as const;

const inputOf = (a: Appearance): AppearanceInput => ({ name: a.name, theme: a.theme, accent: a.accent ?? "", density: a.density, radius: a.radius });
const same = (a: AppearanceInput, b: AppearanceInput) =>
  a.name.trim() === b.name.trim() && a.theme === b.theme && (a.accent ?? "") === (b.accent ?? "") && a.density === b.density && a.radius === b.radius;

export function AppearanceSection() {
  const saved = useAppearance();
  const qc = useQueryClient();
  const toast = useToast();
  const [draft, setDraft] = useState<AppearanceInput | null>(null);
  const [busy, setBusy] = useState(false);
  const form = draft ?? inputOf(saved);
  const dirty = draft !== null && !same(draft, inputOf(saved));

  // Preview the draft on the whole panel; put the saved look back when
  // leaving without saving.
  const savedRef = useRef(saved);
  savedRef.current = saved;
  useEffect(() => { if (draft) setPreview({ ...draft, name: draft.name.trim() || "Passify" }, savedRef.current); }, [draft]);
  useEffect(() => () => setPreview(null, savedRef.current), []);

  const set = (patch: Partial<AppearanceInput>) => setDraft({ ...form, ...patch });
  const setTheme = (theme: AppearanceInput["theme"]) => {
    // A preset accent follows the theme to its matching shade.
    const p = accentPresets.find((x) => x.graphite === form.accent || x.paper === form.accent);
    set({ theme, accent: p ? p[theme] : form.accent });
  };

  const save = async () => {
    setBusy(true);
    try {
      const a = await api.setAppearance({ ...form, name: form.name.trim() });
      setPreview(null, a);
      qc.setQueryData(["appearance"], a);
      setDraft(null);
      toast({ title: "Appearance saved", body: "Everyone using this panel sees it on their next page load." });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };
  const discard = () => { setDraft(null); setPreview(null, saved); };

  return (
    <>
      <div className="card card-pad">
        <div>
          <div className="card-title">Name and icon</div>
          <div className="muted" style={{ fontSize: 13 }}>
            Tell your Passify instances apart. The name shows in the sidebar, the browser tab, the sign-in page, the installed app and alert emails.
          </div>
        </div>
        <label className="field">
          <span>Name</span>
          <input className="input" value={form.name} maxLength={40} placeholder="Passify" onChange={(e) => set({ name: e.target.value })} />
          <small>For example “Client sites”, “Homelab” or “Staging”.</small>
        </label>
        <IconEditor appearance={saved} name={form.name.trim() || "Passify"} accent={form.accent || undefined} />
      </div>

      <div className="card card-pad">
        <div>
          <div className="card-title">Theme</div>
          <div className="muted" style={{ fontSize: 13 }}>Changes preview right away. Save to keep them.</div>
        </div>
        <div className="theme-grid" role="radiogroup" aria-label="Theme">
          {themes.map((t) => (
            <button key={t.id} type="button" role="radio" aria-checked={form.theme === t.id}
              className={"choice theme-choice" + (form.theme === t.id ? " on" : "")} onClick={() => setTheme(t.id)}>
              <ThemeSwatch theme={t.id} accent={form.accent || undefined} />
              <b>{t.label}</b>
              <span>{t.sub}</span>
            </button>
          ))}
        </div>

        <div className="field">
          <span>Accent color</span>
          <div className="swatches">
            <button type="button" className={"swatch default" + (!form.accent ? " on" : "")} onClick={() => set({ accent: "" })}
              title="Theme default" aria-label="Theme default" aria-pressed={!form.accent}>
              <span style={{ background: form.theme === "paper" ? "#3b5bdb" : "#9db4ff" }} />
            </button>
            {accentPresets.slice(1).map((p) => {
              const c = p[form.theme];
              return (
                <button key={p.name} type="button" className={"swatch" + (form.accent === c ? " on" : "")} onClick={() => set({ accent: c })}
                  title={p.name} aria-label={p.name} aria-pressed={form.accent === c}>
                  <span style={{ background: c }} />
                </button>
              );
            })}
            <label className={"swatch custom" + (form.accent && !accentPresets.some((p) => p[form.theme] === form.accent) ? " on" : "")} title="Custom color">
              <input type="color" value={form.accent || (form.theme === "paper" ? "#3b5bdb" : "#9db4ff")} onChange={(e) => set({ accent: e.target.value })} aria-label="Custom accent color" />
              <span />
            </label>
            {form.accent && <code className="faint" style={{ fontSize: 12 }}>{form.accent}</code>}
          </div>
          <small>Links, focus rings, the active step and charts use it.</small>
        </div>

        <div className="row">
          <Slider label="Spacing" value={form.density} min={80} max={125} step={5} ends={["Compact", "Roomy"]} onChange={(density) => set({ density })} />
          <Slider label="Corners" value={form.radius} min={0} max={150} step={25} ends={["Square", "Round"]} onChange={(radius) => set({ radius })} />
        </div>

        <div className="actions" style={{ justifyContent: "space-between" }}>
          <button type="button" className="btn sm" disabled={same(form, { ...form, theme: "graphite", accent: "", density: 100, radius: 100 })}
            onClick={() => set({ theme: "graphite", accent: "", density: 100, radius: 100 })}>Back to defaults</button>
        </div>
      </div>

      {dirty && (
        <div className="save-bar" role="region" aria-label="Unsaved changes">
          <span><b>Previewing</b> <span className="muted">· not saved yet</span></span>
          <span style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn" onClick={discard} disabled={busy}>Discard</button>
            <button type="button" className="btn primary" onClick={save} disabled={busy || !!form.accent && !/^#[0-9a-f]{6}$/i.test(form.accent)}>
              {busy && <span className="spinner" />}Save
            </button>
          </span>
        </div>
      )}
    </>
  );
}

function Slider({ label, value, min, max, step, ends, onChange }: {
  label: string; value: number; min: number; max: number; step: number; ends: [string, string]; onChange: (v: number) => void;
}) {
  return (
    <label className="field">
      <span style={{ display: "flex", justifyContent: "space-between" }}>{label}<span className="faint">{value === 100 ? "Default" : value + "%"}</span></span>
      <input type="range" className="range" min={min} max={max} step={step} value={value} onChange={(e) => onChange(Number(e.target.value))}
        onDoubleClick={() => onChange(100)} />
      <span className="range-ends"><small>{ends[0]}</small><small>{ends[1]}</small></span>
    </label>
  );
}

// ThemeSwatch is a tiny drawing of the panel in a theme.
function ThemeSwatch({ theme, accent }: { theme: "graphite" | "paper"; accent?: string }) {
  return (
    <span className="theme-swatch" data-theme={theme} style={{ ["--accent" as string]: accent || (theme === "paper" ? "#3b5bdb" : "#9db4ff") }} aria-hidden="true">
      <span className="ts-side"><i /><i className="on" /><i /></span>
      <span className="ts-main"><i className="ts-title" /><i className="ts-card"><i className="ts-line" /><i className="ts-link" /></i></span>
    </span>
  );
}

function IconEditor({ appearance, name, accent }: { appearance: Appearance; name: string; accent?: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const icon = appearance.icon;
  const [mode, setMode] = useState<"stock" | "letter" | "image">(icon?.kind ?? "stock");
  // Until someone types letters, they follow the name.
  const [typed, setLetter] = useState(icon?.letter);
  const letter = typed ?? initials(name);
  const [color, setColor] = useState(icon?.color ?? accent ?? "#9db4ff");
  const [busy, setBusy] = useState(false);
  const file = useRef<HTMLInputElement>(null);

  const run = async (fn: () => Promise<Appearance>, done: string) => {
    setBusy(true);
    try {
      const a = await fn();
      qc.setQueryData(["appearance"], a);
      toast({ title: done });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    } finally {
      setBusy(false);
    }
  };
  const saveLetter = () => run(() => api.setIcon({ png: dataURLBase64(letterIcon(letter.trim(), color)), kind: "letter", letter: letter.trim(), color }), "Icon saved");
  const upload = async (f: File) => {
    if (!f.type.startsWith("image/")) {
      toast({ title: "That isn't an image", body: "Pick a PNG, JPEG, SVG or WebP file.", bad: true });
      return;
    }
    let png: string;
    try {
      png = await imageIcon(f);
    } catch {
      toast({ title: "Couldn't read that image", bad: true });
      return;
    }
    await run(() => api.setIcon({ png: dataURLBase64(png), kind: "image" }), "Icon saved");
  };
  const useStock = () => run(() => api.clearIcon(), "Back to the Passify icon");

  const letterChanged = mode === "letter" && (icon?.kind !== "letter" || icon.letter !== letter.trim() || icon.color !== color);
  const colors = [...new Set([accent, "#9db4ff", "#6fd6a8", "#f0b45c", "#ff8f7a", "#d29bff", "#3b5bdb", "#1d1f23"].filter(Boolean) as string[])];

  return (
    <div className="field">
      <span>Icon</span>
      <div className="icon-editor">
        <div className="icon-preview" aria-label="Current icon">
          {mode === "letter" && letter.trim() ? (
            <LetterPreview letter={letter.trim()} color={color} size={64} />
          ) : mode === "stock" ? <BrandMark size={64} /> : <InstanceMark size={64} />}
        </div>
        <div style={{ display: "flex", flexDirection: "column", gap: 10, minWidth: 0, flex: 1 }}>
          <div className="seg sm" role="radiogroup" aria-label="Icon kind">
            <button type="button" className={mode === "stock" ? "on" : ""} onClick={() => setMode("stock")}>Passify</button>
            <button type="button" className={mode === "letter" ? "on" : ""} onClick={() => setMode("letter")}>Letter</button>
            <button type="button" className={mode === "image" ? "on" : ""} onClick={() => setMode("image")}>Image</button>
          </div>
          {mode === "stock" && (
            icon ? <div><button type="button" className="btn sm" disabled={busy} onClick={useStock}>Use the Passify icon</button></div>
              : <small className="faint">The standard Passify mark.</small>
          )}
          {mode === "letter" && (
            <>
              <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                <input className="input sm" style={{ width: 64 }} value={letter} maxLength={2} aria-label="Letters" onChange={(e) => setLetter(e.target.value)} />
                <div className="swatches">
                  {colors.map((c) => (
                    <button key={c} type="button" className={"swatch" + (color === c ? " on" : "")} onClick={() => setColor(c)} aria-label={c} aria-pressed={color === c}>
                      <span style={{ background: c }} />
                    </button>
                  ))}
                  <label className={"swatch custom" + (!colors.includes(color) ? " on" : "")} title="Custom color">
                    <input type="color" value={color} onChange={(e) => setColor(e.target.value)} aria-label="Custom icon color" />
                    <span />
                  </label>
                </div>
              </div>
              <div><button type="button" className="btn sm primary" disabled={busy || !letter.trim() || !letterChanged} onClick={saveLetter}>
                {busy && <span className="spinner" />}Use this icon</button></div>
            </>
          )}
          {mode === "image" && (
            <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
              <input ref={file} type="file" accept="image/png,image/jpeg,image/svg+xml,image/webp" hidden
                onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ""; if (f) void upload(f); }} />
              <button type="button" className="btn sm" disabled={busy} onClick={() => file.current?.click()}>
                {busy && <span className="spinner" />}{icon?.kind === "image" ? "Replace image…" : "Upload image…"}
              </button>
              <small className="faint">Square works best; it's cropped to fit and saved at 512 px.</small>
            </div>
          )}
        </div>
      </div>
      <small>Icons save right away. Phones keep the icon they were installed with: remove and re-add the home-screen app to update it.</small>
    </div>
  );
}

function LetterPreview({ letter, color, size }: { letter: string; color: string; size: number }) {
  return (
    <span className="letter-icon" style={{ width: size, height: size, background: color, color: textOn(color), fontSize: size * (letter.length > 1 ? 0.43 : 0.57) }}>
      {letter.toUpperCase()}
    </span>
  );
}

function initials(name: string) {
  const words = name.trim().split(/\s+/).filter(Boolean);
  if (!words.length || name === "Passify") return "P";
  return (words.length > 1 ? words[0][0] + words[1][0] : words[0][0]).toUpperCase();
}
