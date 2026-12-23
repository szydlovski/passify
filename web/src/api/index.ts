// Typed client for the passifyd API. The panel has no private endpoints:
// everything here is what the CLI and agents use too.

// Each area has its own file; import everything from here.
import { servicesApi } from "./services";
import { dataApi } from "./data";
import { backupsApi } from "./backups";
import { edgeApi } from "./edge";
import { alertsApi } from "./alerts";
import { systemApi } from "./system";

export { ApiError, setUnauthorizedHandler } from "./client";
export * from "./spec";
export * from "./services";
export * from "./data";
export * from "./backups";
export * from "./edge";
export * from "./alerts";
export * from "./system";

export const api = {
  ...servicesApi,
  ...dataApi,
  ...backupsApi,
  ...edgeApi,
  ...alertsApi,
  ...systemApi,
};
