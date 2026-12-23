# Release notes before and after an update

**New**

- Before an update, the update page lists what every version since yours
  changed. `passify update --check` prints the same without installing, and
  assistants read it with `system.release`.
- After an update, each person sees once what's new, also when Passify was
  installed from a file or has no internet.
- Every version's notes are under **Settings → Servers & updates → Updates**.

**Changed**

- `passify update` prints what changes before it installs.
- The screen shown while Passify restarts has the notes to read meanwhile.

**Fixed**

- After `passify login` the browser could show a connection error although the
  sign-in had worked.

**Decisions**

- Someone who never opened the panel after an update isn't shown its notes once
  they are a month old.
- The Passify version that ran before is remembered even when the program was
  replaced by hand. If it isn't known, only the newest notes show.

- "Each person" is each sign-in: people who share the API token share the mark.
- Only versions like 2.0.0 can be released, not 2.0.0-rc.1.

**For the release**

- `CHANGELOG.md` has a draft for 2.0.0. Put the date in place of "draft" when it
  is final: until then the release stops before it builds. 1.6.4 shows only its first 4,000 characters, so keep it shorter.
- The pages in `docs/next/` move into the documentation first: the notes point to
  "Try your NAS".
- `scripts/panel-check/update.mjs` updates a real local Passify from a stand-in
  for GitHub and checks the notes on the way.
