// Unsaved settings of services, kept while someone looks at another page.
// They live in this tab only and end with a reload or signing out.
import type { Service, Spec } from "./api";
import type { Draft } from "./pages/service/draft";

export const drafts = new Map<Service["id"], { draft: Draft; revision: number; spec: Spec }>();
