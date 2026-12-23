---
title: Updates
description: Update Passify from the panel, or let it update itself safely.
---

**Settings → Servers & updates** shows when a newer release is out and installs it: download, checksum, a `--version` check, swap, restart. A version that doesn't start is put back by `passify-rollback.service`. While it restarts, the panel shows an **Updating** screen and reloads by itself.

## What a new version changes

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

## Automatic updates

Tick **Install new releases automatically** and pick an hour. Once a day in that hour Passify installs a new release, but only when:

- nothing is running,
- the last [restore drill](/docs/restore-drills/) passed, and
- a fresh backup of Passify succeeded right before.

Otherwise it waits a day and says why, and alerts once per version.

An update waits for operations that began while it was downloading. When they
take too long, nothing is installed and it says so.

Agents on other servers follow the main server's version by themselves. Development builds never update themselves.

## By hand

Running the installer again upgrades in place:

```sh
curl -fsSL https://github.com/szydlovski/passify/releases/latest/download/install.sh | sudo bash
```

The old binary stays as `/opt/passify/passifyd.prev`.
