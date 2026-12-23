import type { Engine } from "./api";

// Versions offered for a new database and for an upgrade, newest first
// (the official images' tags).
export const ENGINE_VERSIONS: Record<Engine, string[]> = {
  postgres: ["18-alpine", "17-alpine", "16-alpine"],
  mysql: ["8.4", "9"],
  mariadb: ["11", "10.11"],
  mongo: ["8.0", "7.0"],
  redis: ["8-alpine", "7-alpine"],
};

// newerVersions: what a database of this version can be upgraded to.
export function newerVersions(engine: Engine, version: string): string[] {
  const parts = (v: string) => (v.match(/^[\d.]+/)?.[0] ?? "").split(".").map(Number).slice(0, engine === "postgres" ? 1 : 2);
  const cur = parts(version);
  // A Debian-based image stays one: the locales behind text sorting differ.
  const alpine = version.includes("alpine");
  return ENGINE_VERSIONS[engine]
    .filter((v) => {
      const p = parts(v);
      for (let i = 0; i < Math.min(p.length, cur.length); i++) if (p[i] !== cur[i]) return p[i] > cur[i];
      return false;
    })
    .map((v) => (alpine ? v : v.replace(/-alpine$/, "")));
}
