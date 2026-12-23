# Updates: what a new version changes

Goes into `docs/updates.md`.

The update page (**Settings → Servers & updates → Updates**) lists what every
version between yours and the newest one changed. From a terminal:

```sh
passify update --check    # only show what's new
passify update            # show it, then install the latest release
passify update 2.0.0      # a certain version
```

After an update, each person sees the notes once. **What every version changed**
on the update page keeps them all. The notes are part of Passify, so they show
without internet and for a version installed from a file.
