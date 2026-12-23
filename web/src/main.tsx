import { StrictMode, useEffect } from "react";
import { createRoot } from "react-dom/client";
import { createBrowserRouter, Navigate, RouterProvider } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import "./styles.css";
import { Shell } from "./shell";
import { ConfirmProvider, ToastProvider } from "./ui";
import { AuthGate } from "./login";
import { registerServiceWorker } from "./serviceWorker";
import { UpdatingScreen } from "./updating";
import { ApiError, setUnauthorizedHandler, type Session } from "./api";
import { Overview } from "./pages/overview";
import { Projects } from "./pages/projects";
import { Later } from "./pages/later";
import { Crash } from "./crash";
import { SkelPage } from "./loading";
import { loadPartsWhenIdle, part, reloadOnMissingPart } from "./part";
import { trackVisibleArea } from "./viewport";

// The first page needs little of the panel; each of these is a file of its
// own, fetched ahead once the browser has nothing else to do.
const ProjectPage = part(() => import("./pages/project"), "ProjectPage", <SkelPage tabs={4} />);
const ServicePage = part(() => import("./pages/service"), "ServicePage", <SkelPage tabs={6} />);
const Deployments = part(() => import("./pages/deployments"), "Deployments");
const Backups = part(() => import("./pages/backups"), "Backups");
const DropPage = part(() => import("./pages/drop"), "DropPage");
const ServerPage = part(() => import("./pages/server"), "ServerPage");
const UpdatePage = part(() => import("./pages/update"), "UpdatePage");
const VersionsPage = part(() => import("./pages/update"), "VersionsPage");
const Settings = part(() => import("./pages/settings"), "Settings", <SkelPage tabs={6} />);
const GitHubCallback = part(() => import("./pages/settings"), "GitHubCallback");
const Consent = part(() => import("./pages/consent"), "Consent");

const qc = new QueryClient({
  defaultOptions: { queries: {
    staleTime: 5_000, refetchOnWindowFocus: true,
    // One more try when the server broke or didn't answer in time to matter;
    // a refusal (not found, not allowed) won't change by asking again.
    retry: (n: number, e: Error) => n < 1 && !(e instanceof ApiError && ((e.status >= 400 && e.status < 500) || e.code === "timeout")),
    // The server may be on this machine or network, so ask it even when the
    // browser thinks it is offline.
    networkMode: "always",
  }, mutations: { networkMode: "always" } },
});

setUnauthorizedHandler(() => qc.setQueryData(["session"], (old: Session | undefined) => ({
  ...old, signedIn: false, user: undefined, methods: old?.methods ?? ["token"],
})));

// PreviewSignin finishes a preview visitor's sign-in: once signed in to the
// panel, the daemon hands the preview a one-time code and sends them back.
function PreviewSignin() {
  useEffect(() => { window.location.replace("/api/v1/previews/signin" + window.location.search); }, []);
  return null;
}

function Moved({ to }: { to: string }) {
  return <Navigate to={to + window.location.search} replace />;
}

const router = createBrowserRouter([
  { path: "/oauth/authorize", element: <Consent />, errorElement: <Crash /> },
  { path: "/preview-signin", element: <PreviewSignin />, errorElement: <Crash /> },
  {
    element: <Shell />,
    errorElement: <Crash />,
    children: [{ errorElement: <Crash />, children: [
      { path: "/", element: <Overview /> },
      { path: "/projects", element: <Projects /> },
      { path: "/p/:project", element: <ProjectPage /> },
      { path: "/p/:project/:env", element: <ProjectPage /> },
      { path: "/p/:project/:env/:service", element: <ServicePage /> },
      { path: "/p/:project/:env/:service/:tab", element: <ServicePage /> },
      { path: "/activity", element: <Deployments /> },
      { path: "/backups", element: <Backups /> },
      { path: "/drop", element: <DropPage /> },
      // Views that moved: old links and bookmarks still land somewhere useful.
      { path: "/deployments", element: <Moved to="/activity" /> },
      { path: "/domains", element: <Moved to="/settings/domains" /> },
      { path: "/agents", element: <Moved to="/settings/access" /> },
      { path: "/databases", element: <Moved to="/projects" /> },
      { path: "/servers/:id", element: <ServerPage /> },
      { path: "/update", element: <UpdatePage /> },
      { path: "/update/versions", element: <VersionsPage /> },
      { path: "/settings", element: <Settings /> },
      { path: "/settings/:section", element: <Settings /> },
      { path: "/settings/github/callback", element: <GitHubCallback /> },
      { path: "*", element: <Later view="404" /> },
    ] }],
  },
]);

registerServiceWorker();

reloadOnMissingPart();
loadPartsWhenIdle();
trackVisibleArea();

// Not every browser holds the script back until the styles are there. If they
// don't come at all, a plain panel is better than none.
async function styles() {
  const late = [...document.querySelectorAll<HTMLLinkElement>("link[rel=stylesheet]")].filter((l) => !l.sheet);
  if (!late.length) return;
  const loaded = late.map((l) => new Promise((done) => { l.onload = l.onerror = done; }));
  await Promise.race([Promise.all(loaded), new Promise((done) => setTimeout(done, 10_000))]);
}

void styles().then(() => createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <ToastProvider>
        <ConfirmProvider>
          <AuthGate>
            <RouterProvider router={router} />
          </AuthGate>
          <UpdatingScreen />
        </ConfirmProvider>
      </ToastProvider>
    </QueryClientProvider>
  </StrictMode>,
));
