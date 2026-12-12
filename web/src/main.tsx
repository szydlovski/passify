import { StrictMode, useEffect } from "react";
import { createRoot } from "react-dom/client";
import { createBrowserRouter, RouterProvider } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import "./styles.css";
import { Shell } from "./shell";
import { ConfirmProvider, ToastProvider } from "./ui";
import { AuthGate } from "./login";
import { registerServiceWorker } from "./notifications";
import { UpdatingScreen } from "./updating";
import { setUnauthorizedHandler, type Session } from "./api";
import { Overview } from "./pages/overview";
import { Projects } from "./pages/projects";
import { ProjectPage } from "./pages/project";
import { ServicePage } from "./pages/service";
import { Deployments } from "./pages/deployments";
import { Domains } from "./pages/domains";
import { Backups } from "./pages/backups";
import { Databases } from "./pages/databases";
import { Later } from "./pages/later";
import { ServerPage } from "./pages/server";
import { GitHubCallback, Settings } from "./pages/settings";
import { Crash } from "./crash";
import { Agents } from "./pages/agents";
import { Consent } from "./pages/consent";

const qc = new QueryClient({
  defaultOptions: { queries: { staleTime: 5_000, refetchOnWindowFocus: true, retry: 1 } },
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
      { path: "/deployments", element: <Deployments /> },
      { path: "/domains", element: <Domains /> },
      { path: "/databases", element: <Databases /> },
      { path: "/backups", element: <Backups /> },
      { path: "/agents", element: <Agents /> },
      { path: "/servers/:id", element: <ServerPage /> },
      { path: "/settings", element: <Settings /> },
      { path: "/settings/:section", element: <Settings /> },
      { path: "/settings/github/callback", element: <GitHubCallback /> },
      { path: "*", element: <Later view="404" /> },
    ] }],
  },
]);

registerServiceWorker();

createRoot(document.getElementById("root")!).render(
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
);
