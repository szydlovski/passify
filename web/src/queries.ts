// Queries that open a page from what the panel already has. Lists carry the
// same projects and services as their own pages, so a click from a list shows
// the page at once and refreshes it behind the scenes.
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { api, type Project, type Service } from "./api";

type ProjectData = { project: Project; services: Service[] };

const updated = (qc: QueryClient, key: string[]) => qc.getQueryState(key)?.dataUpdatedAt ?? 0;

export function useProject(name: string) {
  const qc = useQueryClient();
  return useQuery({
    queryKey: ["project", name],
    queryFn: () => api.project(name),
    initialData: (): ProjectData | undefined => {
      const project = qc.getQueryData<Project[]>(["projects"])?.find((p) => p.name === name);
      const services = qc.getQueryData<Service[]>(["services"]);
      return project && services && { project, services: services.filter((s) => s.projectId === project.id) };
    },
    // As old as the older list, so it still refreshes when that is stale.
    initialDataUpdatedAt: () => Math.min(updated(qc, ["projects"]), updated(qc, ["services"])),
  });
}

export function useServiceData(project: string, env: string, name: string) {
  const qc = useQueryClient();
  const id = `${project}.${env}.${name}`;
  const find = (list?: Service[]) => list?.find((s) => s.project === project && s.environment === env && s.name === name && s.spec);
  const fromProject = () => find(qc.getQueryData<ProjectData>(["project", project])?.services);
  const fromList = () => find(qc.getQueryData<Service[]>(["services"]));
  const newer = () => updated(qc, ["project", project]) > updated(qc, ["services"]);
  return useQuery({
    queryKey: ["service", id],
    queryFn: () => api.service(id),
    initialData: () => (newer() ? fromProject() ?? fromList() : fromList() ?? fromProject()),
    initialDataUpdatedAt: () => Math.min(...[updated(qc, ["project", project]), updated(qc, ["services"])].filter(Boolean)),
  });
}
