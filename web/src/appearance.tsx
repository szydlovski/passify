import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, type Appearance, type AppearanceInput, type ThemeId } from "./api";
import { BrandMark } from "./ui";

// How this instance looks. The daemon puts it into index.html (so the first
// paint is right); the panel keeps it in sync and Settings previews edits.

export const defaultAppearance: Appearance = { name: "Passify", theme: "graphite", density: 100, radius: 100, themes: ["graphite", "paper", "neon", "ivory", "lagoon"] };

// The built-in themes. Each is a set of CSS variables in styles.css; this
// is what the panel needs to know about them outside CSS.
export const themeInfo: Record<ThemeId, { label: string; sub: string; light: boolean; bg: string; accent: string }> = {
  graphite: { label: "Graphite", sub: "Dark, the Passify default", light: false, bg: "#0e0e0e", accent: "#9db4ff" },
  paper: { label: "Paper", sub: "Light, for daylight and big screens", light: true, bg: "#f6f6f3", accent: "#3b5bdb" },
  neon: { label: "Neon", sub: "Cyberpunk: neon on black, techno type", light: false, bg: "#07060c", accent: "#f5ec00" },
  ivory: { label: "Ivory", sub: "Minimal retro: ink on paper, all mono", light: true, bg: "#f3efe4", accent: "#d2401e" },
  lagoon: { label: "Lagoon", sub: "Deep teal and aqua, soft and round", light: false, bg: "#0b1b20", accent: "#32e6e2" },
};
export const themeOf = (t: string) => themeInfo[t as ThemeId] ?? themeInfo.graphite;

function injected(): Appearance | undefined {
  const el = document.getElementById("passify-appearance");
  if (!el?.textContent) return undefined;
  try {
    return JSON.parse(el.textContent) as Appearance;
  } catch {
    return undefined;
  }
}

export function useAppearance() {
  const q = useQuery({ queryKey: ["appearance"], queryFn: api.appearance, initialData: injected, initialDataUpdatedAt: 0, staleTime: 60_000, meta: { quiet: true } });
  return q.data ?? defaultAppearance;
}

// applyAppearance puts a look on the page: the theme, the adjustments, the
// tab title and the icon.
export function applyAppearance(a: AppearanceInput & { iconUrl?: string }) {
  const root = document.documentElement;
  root.dataset.theme = a.theme;
  if (a.accent) root.style.setProperty("--accent", a.accent);
  else root.style.removeProperty("--accent");
  root.style.setProperty("--d", String((a.density || 100) / 100));
  root.style.setProperty("--r", String((a.radius ?? 100) / 100));
  const t = themeOf(a.theme);
  setMeta("color-scheme", t.light ? "light" : "dark");
  setMeta("theme-color", t.bg);
  setMeta("apple-mobile-web-app-title", a.name || "Passify");
  if (a.iconUrl !== undefined) {
    const v = a.iconUrl ? a.iconUrl.slice(a.iconUrl.indexOf("?")) : "";
    setIcon(a.iconUrl ? "/brand/icon-192.png" + v : null);
  }
}

function setMeta(name: string, content: string) {
  const el = document.querySelector<HTMLMetaElement>(`meta[name="${name}"]`);
  if (el) el.content = content;
}

const stockIcon = document.querySelector<HTMLLinkElement>('link[rel="icon"]')?.href;
function setIcon(href: string | null) {
  const el = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
  if (!el) return;
  if (href) {
    el.type = "image/png";
    el.href = href;
  } else if (stockIcon && !stockIcon.includes("/brand/")) {
    el.removeAttribute("type");
    el.href = stockIcon;
  } else {
    // Loaded with a custom icon: the unversioned URL serves the stock one.
    el.href = "/brand/icon-192.png";
  }
}

// While Settings previews an unsaved look, it wins over the saved one.
let preview: AppearanceInput | null = null;
export function setPreview(p: AppearanceInput | null, saved: Appearance) {
  preview = p;
  applyAppearance(p ? { ...p, iconUrl: saved.iconUrl } : saved);
}

// AppearanceSync keeps the page in step with the saved look, and puts the
// instance's name in the tab title.
export function AppearanceSync({ title }: { title?: string }) {
  const a = useAppearance();
  useEffect(() => { applyAppearance(preview ? { ...preview, iconUrl: a.iconUrl } : a); }, [a]);
  useEffect(() => {
    document.title = title ? `${title} · ${a.name}` : a.name;
  }, [title, a.name]);
  return null;
}

// InstanceMark is the instance's icon: its own, or the Passify mark.
export function InstanceMark({ size = 28, appearance }: { size?: number; appearance?: Appearance }) {
  const live = useAppearance();
  const a = appearance ?? live;
  if (a.iconUrl) {
    return <img className="brand-mark" src={a.iconUrl} width={size} height={size} alt="" />;
  }
  return <BrandMark size={size} />;
}

// ---------- icons ----------

// Accent presets, a shade for dark themes and one for light ones.
export const accentPresets = [
  { name: "Periwinkle", dark: "#9db4ff", light: "#3b5bdb" },
  { name: "Mint", dark: "#6fd6a8", light: "#14845a" },
  { name: "Amber", dark: "#f0b45c", light: "#b35c00" },
  { name: "Coral", dark: "#ff8f7a", light: "#cf4a2f" },
  { name: "Orchid", dark: "#d29bff", light: "#8549cc" },
  { name: "Sky", dark: "#6cc7f2", light: "#0a7ab8" },
];
export const presetShade = (p: (typeof accentPresets)[number], theme: string) => (themeOf(theme).light ? p.light : p.dark);

// letterIcon draws a 512 px square icon with one or two letters.
export function letterIcon(letter: string, color: string): string {
  const c = document.createElement("canvas");
  c.width = c.height = 512;
  const g = c.getContext("2d")!;
  g.fillStyle = color;
  roundRect(g, 0, 0, 512, 512, 112);
  g.fill();
  g.fillStyle = textOn(color);
  const text = letter.toUpperCase();
  g.font = `600 ${text.length > 1 ? 220 : 290}px "Inter Variable", Inter, system-ui, sans-serif`;
  g.textAlign = "center";
  g.textBaseline = "middle";
  // Optical centre: caps sit a touch above the box centre.
  g.fillText(text, 256, 272);
  return c.toDataURL("image/png");
}

// imageIcon fits an uploaded picture into a 512 px square (cover crop).
export async function imageIcon(file: File): Promise<string> {
  const url = URL.createObjectURL(file);
  try {
    const img = new Image();
    img.src = url;
    await img.decode();
    const c = document.createElement("canvas");
    c.width = c.height = 512;
    const g = c.getContext("2d")!;
    const w = img.naturalWidth || 512, h = img.naturalHeight || 512;
    const s = Math.max(512 / w, 512 / h);
    g.imageSmoothingQuality = "high";
    g.drawImage(img, (512 - w * s) / 2, (512 - h * s) / 2, w * s, h * s);
    return c.toDataURL("image/png");
  } finally {
    URL.revokeObjectURL(url);
  }
}

function roundRect(g: CanvasRenderingContext2D, x: number, y: number, w: number, h: number, r: number) {
  g.beginPath();
  g.moveTo(x + r, y);
  g.arcTo(x + w, y, x + w, y + h, r);
  g.arcTo(x + w, y + h, x, y + h, r);
  g.arcTo(x, y + h, x, y, r);
  g.arcTo(x, y, x + w, y, r);
  g.closePath();
}

// textOn picks black or white text for a background color.
export function textOn(hex: string): string {
  const n = parseInt(hex.slice(1), 16);
  const [r, g, b] = [(n >> 16) & 255, (n >> 8) & 255, n & 255].map((v) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b > 0.4 ? "#111216" : "#ffffff";
}

export const dataURLBase64 = (u: string) => u.slice(u.indexOf(",") + 1);
