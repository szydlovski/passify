import { Link } from "react-router";
import { Crumbs, Empty } from "../ui";

const copy: Record<string, { title: string; crumb: string; body: string }> = {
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
