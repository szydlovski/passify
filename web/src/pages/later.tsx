import { Link } from "react-router";
import { Crumbs, Empty } from "../ui";

const copy: Record<string, { title: string; crumb: string; body: string }> = {
  backups: {
    title: "Backups are next",
    crumb: "Backups",
    body: "Scheduled Postgres dumps to S3, with restores you can test. None of today's Dokploy services use backups, so this comes after the move.",
  },
  agents: {
    title: "Agent access is next",
    crumb: "Agents",
    body: "The MCP server is ready: build passify-mcp and add it to Claude Code or Claude Desktop (see the README). It has a dozen core tools plus search-and-call for the full API, and everything it starts shows up in Deployments as “Claude via MCP”.",
  },
  "404": { title: "Nothing here", crumb: "Not found", body: "This page does not exist." },
};

export function Later({ view }: { view: string }) {
  const c = copy[view];
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: c.crumb }]} /></div>
      <Empty title={c.title} action={<Link to="/projects">Go to projects</Link>}>{c.body}</Empty>
    </>
  );
}
