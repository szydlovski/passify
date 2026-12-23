import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api } from "../../api";
import { bytes } from "../../metrics";

// SharedPostgresCard: the Postgres server shared databases live on.
export function SharedPostgresCard() {
  const q = useQuery({ queryKey: ["shared-postgres"], queryFn: api.sharedPostgres });
  const d = q.data;
  if (!d || (!d.running && d.services.length === 0)) return null;
  return (
    <div className="card card-pad">
      <div className="card-title">Shared Postgres</div>
      <div className="muted" style={{ fontSize: 13 }}>
        One Postgres {d.version.replace(/-alpine$/, "")} server on the main server for every shared database, each with its own login.{" "}
        {d.running ? <>Running, {d.databases} database{d.databases === 1 ? "" : "s"}, {bytes(d.sizeBytes)}.</> : <>Not running: it starts with the next deploy of a shared database.</>}
      </div>
      {d.services.length > 0 && (
        <div className="table-wrap" style={{ marginTop: 10 }}><table className="t">
          <thead><tr><th>Service</th><th>Database</th><th>Connections</th></tr></thead>
          <tbody>
            {d.services.map((x) => (
              <tr key={x.id}>
                <td><Link to={`/p/${x.service.split(".").join("/")}`}>{x.service}</Link>{!x.deployed && <span className="muted"> · not deployed</span>}</td>
                <td className="mono">{x.database}</td>
                <td className="mono">{x.connections}</td>
              </tr>
            ))}
          </tbody>
        </table></div>
      )}
    </div>
  );
}

// SharedStorageCard: the storage server shared buckets live on.
export function SharedStorageCard() {
  const q = useQuery({ queryKey: ["shared-storage"], queryFn: api.sharedStorage });
  const d = q.data;
  if (!d || (!d.running && d.services.length === 0)) return null;
  return (
    <div className="card card-pad">
      <div className="card-title">Shared storage</div>
      <div className="muted" style={{ fontSize: 13 }}>
        One storage server on the main server for every shared bucket, each with its own key.{" "}
        {d.running ? <>Running, {bytes(d.sizeBytes)}.</> : <>Not running: it starts with the next deploy of a shared bucket.</>}
      </div>
      {d.services.length > 0 && (
        <div className="table-wrap" style={{ marginTop: 10 }}><table className="t">
          <thead><tr><th>Service</th><th>Files</th><th>Size</th><th>Limit</th></tr></thead>
          <tbody>
            {d.services.map((x) => (
              <tr key={x.id}>
                <td><Link to={`/p/${x.service.split(".").join("/")}`}>{x.service}</Link>{!x.deployed && <span className="muted"> · not deployed</span>}</td>
                <td className="mono">{x.objects}</td>
                <td className="mono">{bytes(x.bytes)}</td>
                <td className="mono">{x.quota ? `${x.quota} GiB` : <span className="faint">none</span>}</td>
              </tr>
            ))}
          </tbody>
        </table></div>
      )}
    </div>
  );
}
