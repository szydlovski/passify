# Panel: never blank, quicker with many services

**New**

- Every page shows its outline at once while its data loads. Before, project,
  service, server and several settings pages stayed empty until the server
  answered.
- A project or service opened from a list shows right away, from what the list
  already loaded, and refreshes behind the scenes.
- When the server is slow, can't be reached or fails, a bar at the top says so
  and the panel keeps trying. What already loaded stays on screen, with any
  edits you haven't saved.

**Changed**

- A first visit on a slow connection shows the loading screen at once and takes
  about a third of the time: the panel's files are sent compressed.
- The overview no longer says "All good" before it knows, and a project that
  failed to load is no longer called "not found".
- A setting changed by someone else, an agent or a rollback no longer shows as
  your own unsaved change.
- Many deploys at once ask the server for about a tenth of the updates they did,
  and long build logs draw several times faster. A long log shows its last 1,500
  lines, with a button for the earlier ones.
- A page left open across an update loads the new panel when it needs to.

**Decisions**

- A read that isn't answered in 60 seconds counts as failed. Changes are never
  cut off.

**For developers**

- `web/src/loading.tsx` has the skeletons: `if (!q.data) return <Waiting q={q} what="the backups" />`.
- `scripts/panel-check/check.mjs` opens every page of a local Passify with a
  slow and a failing server, and fails on a blank one.
