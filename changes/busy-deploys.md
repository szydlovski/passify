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
- An edit saved while `passify.json` was being applied, or a shared variable
  saved during a copy of variables, is no longer overwritten. Shared variables
  saved at the same moment no longer fail with an internal error.
- `passify.json` is checked as a whole: two services on one address or public
  port are refused, one commit can hand an address from one service to another,
  and ports left to Passify differ.
- A misspelled setting inside a service in `passify.json` is refused and named,
  as the API does. Before, it was left out in silence.
- An exported `passify.json` with a host-access compose stack can be applied
  again: host access stays in Passify and is listed under the notes.
- Pull requests closed while their preview is set up lose it, a push during the
  removal of an expired preview gets a new one, and a preview put to sleep while
  it wakes shows as asleep.
- Refused requests leave nothing behind: a service that can't be created no
  longer declares its inputs, and a deploy refused after saving says that the
  settings are saved.
- Assistants see response headers as they are, and a hidden value that has
  nothing behind it is refused, not saved as `<hidden>`.

**Changed**

- `passify db upgrade` and `passify db forget` need `--yes`. Scripts that use
  them have to add it.
- An environment that follows a repository's `passify.json` refuses any other
  file (`passify up`, or a file sent to the API), as it refuses edits. Stop
  following the repository first.

**To do by hand**

- If a push fails with "unknown field" after the update, correct the named
  setting in `passify.json`: it had no effect before.
