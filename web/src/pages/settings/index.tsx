import { useEffect } from "react";
import { Navigate, useParams, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api";
import { Crumbs, SectionLayout, useReadOnly, useToast } from "../../ui";
import { NotificationsSection } from "../../notifications";
import { LogHistoryCard } from "../../logHistory";
import { RegistriesCard } from "../../registries";
import { DeployTokensCard } from "../../deployTokens";
import { PlatformDomainCard } from "../../platform";
import { AppearanceSection } from "../../appearanceSettings";
import { BackupSettings } from "../backups";
import { ServersSettings } from "../server";
import { Domains } from "../domains";
import { Agents } from "../agents";
import { SharedPostgresCard, SharedStorageCard } from "./servers";
import { Connect, Connected } from "./github";
import { SignInCard, ReadOnlyTokenCard, SessionsCard } from "./access";
import { CopyField } from "./copyField";
import { PanelDomainCard } from "./domains";
import { TrafficSettingsCard, PortsSettingsCard, AddressCard } from "./network";
import { DNSCard, TunnelCard } from "./dns";
import { Waiting } from "../../loading";

export { GitHubCallback } from "./github";

// Settings is the one home for everything set once. Sections follow what a
// person is trying to do, not which subsystem holds the setting.
const sections = [
  { id: "general", label: "General", icon: "palette" },
  { id: "access", label: "Access", icon: "lock" },
  { id: "domains", label: "Domains", icon: "domains" },
  { id: "network", label: "Network", icon: "cloud" },
  { id: "backups", label: "Backups", icon: "backups" },
  { id: "integrations", label: "Integrations", icon: "plug" },
  { id: "alerts", label: "Alerts", icon: "bell" },
  { id: "servers", label: "Servers & updates", icon: "server" },
] as const;

// Section ids from before the regrouping, so old links keep working.
const MOVED: Record<string, string> = { "sign-in": "access", server: "network", appearance: "general", agents: "access" };

type SectionId = (typeof sections)[number]["id"];

export function Settings() {
  const { section = "general" } = useParams();
  const [params, setParams] = useSearchParams();
  const qc = useQueryClient();
  const toast = useToast();
  const gh = useQuery({ queryKey: ["github"], queryFn: api.github });
  const readOnly = useReadOnly();

  // GitHub sends people back here after they install or change the App.
  useEffect(() => {
    if (params.get("installed") || params.get("installation_id")) {
      qc.invalidateQueries({ queryKey: ["github"] });
      qc.invalidateQueries({ queryKey: ["github", "repos"] });
      toast({ title: "GitHub access updated" });
      setParams({}, { replace: true });
    }
  }, [params, qc, setParams, toast]);

  // GitHub's setup URL is /settings/github; it lives under Integrations.
  if (section === "github") return <Navigate to={"/settings/integrations" + location.search} replace />;
  if (MOVED[section]) return <Navigate to={`/settings/${MOVED[section]}${location.hash}`} replace />;
  const active = sections.find((x) => x.id === section);
  if (!active) return <Navigate to="/settings" replace />;

  const body: Record<SectionId, React.ReactNode> = {
    general: <AppearanceSection />,
    access: <>
      <SignInCard />
      <ReadOnlyTokenCard />
      <DeployTokensCard CopyField={CopyField} />
      <SessionsCard />
      <Agents embedded />
    </>,
    domains: <>
      <Domains embedded />
      <PanelDomainCard />
      <PlatformDomainCard />
    </>,
    network: <>
      <AddressCard />
      <DNSCard />
      <TunnelCard />
      <PortsSettingsCard />
      <TrafficSettingsCard />
    </>,
    backups: <BackupSettings />,
    integrations: <>
      {!gh.data ? <Waiting q={gh} what="GitHub" /> : gh.data.connected ? <Connected info={gh.data} /> : <Connect />}
      <RegistriesCard />
      <LogHistoryCard />
    </>,
    alerts: <NotificationsSection />,
    servers: <>
      <ServersSettings />
      <SharedPostgresCard />
      <SharedStorageCard />
    </>,
  };

  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Settings", to: "/settings" }, { label: active.label }]} /></div>
      <div className="page-head"><h1>Settings</h1></div>
      <SectionLayout active={active.id} sections={sections.map((x) => ({ ...x, to: `/settings/${x.id}` }))}>
        <fieldset className="lock-set" disabled={readOnly}><div className="settings-body">{body[active.id]}</div></fieldset>
      </SectionLayout>
    </>
  );
}
