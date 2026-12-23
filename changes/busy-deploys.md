# Deploys, saves and settings files

**Fixed**

- A push, or an applied `passify.json`, that arrives while its service is busy
  is now deployed when the service is free, also after a restart of Passify.
  Several of them make one deploy of the newest version. Before, it was skipped
  or stayed "Changes not deployed".
- **Save & deploy** of a domain also deploys what was saved before and never
  deployed. Before, that was shown as deployed though it didn't run.
- A push whose `passify.json` couldn't be read or applied can be sent again with
  GitHub's **Redeliver**.
- `passify up` and `passify stack apply` say when a deploy waits for something
  else, and stop after two minutes in which nothing runs, not after an hour.
