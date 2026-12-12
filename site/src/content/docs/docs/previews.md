---
title: Environments and previews
description: Copy an environment, and get a full preview for every pull request.
---

## Copying an environment

**New environment** can start as a copy of another. Every service's settings and the shared variables are copied; databases and volumes start empty; custom domains become [platform addresses](/docs/domains/#platform-domain), and variables that mention the old addresses are rewritten to the new ones.

## Pull request previews

Turn them on from the project's **Settings → Set up previews** (the **Previews** tab, once any are open). Every pull request on a repository the project builds from then gets an environment `pr-<number>`, a copy of the base environment (production by default):

- Services whose watched paths the pull request touches are **built from its branch**; the rest reuse the base's images.
- Databases start **empty** (an optional seed command runs once) or **from the base's latest app backup**.
- GitHub gets a **deployment** with a View deployment button, and **one comment**, kept up to date, listing the addresses.
- Pushing to the branch redeploys. Closing or merging removes the preview and its data.

A pull request that edits [`passify.json`](/docs/stack-file/) gets a preview with the edit applied.

### Rules per project

| Setting | Default |
|---|---|
| At most N previews at once | 3 |
| Removed some hours after the last push | 72 |
| Put to sleep after idle minutes (the next request wakes it) | off |
| Who may open them | People signed in to the panel |

Access can also be a shared password, or anyone.

### Variables

Override variables per preview with `${{preview.url}}`, `${{preview.host}}`, `${{preview.number}}` and `${{preview.branch}}`, for example an OAuth callback URL.

### GitHub permissions

The GitHub App needs **Pull requests** and **Deployments** (read and write) and the **Pull request** event. The Previews tab says what's missing. A platform domain is required.
