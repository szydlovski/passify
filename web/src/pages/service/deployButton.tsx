import { useNavigate } from "react-router";
import { api, type Service } from "../../api";
import { ActionButton } from "../../ui";

export function DeployButton({ s }: { s: Service }) {
  const nav = useNavigate();
  return (
    <ActionButton label="Deploy" busyLabel="Deploying" kind="deploy" variant="primary" service={s}
      run={() => api.action(s.id, "deploy")}
      onStarted={(op) => nav(`/p/${s.project}/${s.environment}/${s.name}/deployments?op=${op.id}`)} />
  );
}
