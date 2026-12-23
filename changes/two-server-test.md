# Tests against real servers

**Changed**

- For development: `scripts/e2e-fleet/fleet.sh` starts two real servers on one
  machine, and `scripts/e2e-fleet/run.sh` tests a stack spread over both while
  the link is cut and either side is frozen or killed.
- `scripts/e2e-fleet/update.py` updates an older release, filled with every
  kind of service, to a new build and compares everything before and after.
- `make e2e` now also drives the CLI (every command) and MCP (all 15 tools)
  against a real Passify, with full and with read-only access.
- For development: `make e2e-panel` opens the panel in a real browser against a
  real Passify: first run, deploys, variables, domains, backups, every page on
  a phone and with read-only access. A console error fails it.

**Fixed**

- A second server whose update didn't work the first time tries again after a
  minute, then less and less often, instead of only once an hour.
- An internal error in a request an assistant made could stop all of Passify.
  Now only that request fails.
- Creating a service for an upload, on a Passify without a panel domain, was
  refused but left an empty service behind.
