import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api } from "../api";
import { Crumbs, Empty, StatusDot } from "../ui";

export function Databases() {
  const services = useQuery({ queryKey: ["services"], queryFn: api.services });
  const dbs = (services.data ?? []).filter((s) => s.kind === "database");
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Databases" }]} /></div>
      <div className="page-head"><h1>Databases</h1></div>
      {services.data && dbs.length === 0 ? (
        <Empty title="No databases">Create a database inside a project: Postgres, MySQL, MariaDB or Redis. It gets a volume, a generated password and a health check.</Empty>
      ) : (
        <div className="card table-wrap">
          <table className="t">
            <thead><tr><th>Database</th><th>Project</th><th>Status</th><th>Version</th><th>Data</th></tr></thead>
            <tbody>
              {dbs.map((s) => (
                <tr key={s.id}>
                  <td><Link to={`/p/${s.project}/${s.environment}/${s.name}`} style={{ color: "var(--text-strong)", fontWeight: 600 }}>{s.name}</Link>
                    <div className="mono faint" style={{ fontSize: 11 }}>{s.spec?.database?.database}</div></td>
                  <td className="muted">{s.project} / {s.environment}</td>
                  <td><StatusDot s={s} /></td>
                  <td className="mono" style={{ fontSize: 12 }}>{s.spec?.database?.engine ?? "postgres"}:{s.spec?.database?.version}</td>
                  <td className="mono muted" style={{ fontSize: 12 }}>{s.spec?.volumes?.[0]?.target}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}
