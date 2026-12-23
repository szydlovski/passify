---
title: Updates
description: Update Passify from the panel, or let it update itself safely.
---

**Settings → Servers & updates** shows when a newer release is out and installs it: download, checksum, a `--version` check, swap, restart. If the new version doesn't start, the previous one comes back by itself: within about half a minute when it fails at once, otherwise after its third failed start. While it restarts, the panel shows an **Updating** screen and reloads by itself.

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

The old binary stays as `/opt/passify/passifyd.prev`, and comes back by itself when the new one doesn't start.

## Going back to an older version

:::caution
Before 2.0.0, Passify knows no protected domains: going back to 1.6.4 opens every domain with a password, a sign-in or an address list to everyone.
:::

An older version ignores settings it doesn't know. Passify refuses to install one until you confirm, and names the domains and services it concerns. In the panel, choose **Install from file…** and confirm; or:

```sh
passify update 1.6.4 --older     # from a terminal
… | sudo bash -s -- --version 1.6.4 --older     # with the installer, on the server
```

Don't save a service, a backup or a storage setting on the older version: that drops the settings it doesn't know for good.
