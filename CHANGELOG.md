# What's new in Passify

One section per version, newest first. Passify shows these notes before and
after an update, and a release can't be published without its section. Pieces
of work that aren't released yet are in `changes/`.

## 2.0.0 (draft)

Nothing to do after the update: your settings, services and history are taken over. The first deploy of an app without a Dockerfile builds everything once more.

### New

- **Backups in several places.** Copy them to S3 buckets, a NAS or server over SFTP, or a mounted folder, each with its own rule for how long to keep them. One place failing doesn't stop the others. Add places under Settings → Backups.
- **Database upgrades.** Move Postgres, MySQL or MariaDB to a new major version with its data. The database is unavailable while its data is copied. Passify checks the copy before it switches, starts the old version again if anything fails, and keeps the old data for 7 days.
- **Databases out of compose stacks.** Move a Postgres, MySQL or MariaDB into a service of its own, with its data. If the compose file is in Git, you change it there; Passify shows how.
- **Shared buckets.** Many buckets on one storage server, each with its own key. The panel suggests this for new ones.
- **Protected domains.** Ask for a password or a Passify sign-in, allow only some addresses, and keep paths such as webhooks open.
- **Redirects and headers.** Add www and redirect it in one click, set response headers, turn on strict HTTPS.
- **Uptime checks.** Turn them on for a domain: every minute, with an alert after three failures and 30 days of history.
- **More alerts.** Servers that go offline and certificates about to run out, also on Discord and Telegram.
- **Release notes.** You see what every new version changes before you update and once after. In a terminal: `passify update --check`.
- Delete a whole project with its services, under the project's Settings.

### Better

- **No more blank pages.** Every page shows its outline at once, and what's loaded stays when the server is slow. One unreachable server no longer holds up the others' pages.
- **Quicker on slow connections.** The first visit over a weak phone connection takes about a third of the time.
- **Faster rebuilds.** Changing a variable no longer installs an app's packages again. If the packages themselves need a new variable, choose Rebuild from scratch.
- **Better on a phone.** Solid bars, bigger buttons, and dialogs that stay above the keyboard.
- A failed deploy whose old version still runs is shown calmly, with the container's last lines. You can dismiss it.
- Services on a server that can't be reached can be deleted. What's left there is removed when it answers again.
- A compose stack whose migration finished well shows Running, not partly running.
- A backup that a restart cut short is marked as failed instead of running for good.

### Works differently

- The major version of a Postgres, MySQL or MariaDB can't be changed in its settings any more; use Upgrade, which keeps the data.
- A domain listed by name always wins over a wildcard that covers it.
- `passify.json` refuses fields it doesn't know inside `domains`, so a typo can't leave a domain open.
- Backup copies on this server are counted for each database or volume, not for each run, so more of them can stay.
- A server can't be removed while something still runs on it.
- One alert a day for a backup place that takes no copies, instead of one for every backup.

If you go back to 1.6.4, don't save storage settings there: it would drop the SFTP and folder places.

### If you want them

- Alerts for offline servers and certificates are off. Tick them under Settings → Alerts.
- To copy backups to a NAS, follow "Try your NAS" in the documentation.

## 1.6.4 (2026-12-18)

- Private repositories of your organizations work: connecting GitHub now offers to make Passify's GitHub App installable on other accounts.

## 1.6.3 (2026-12-17)

- Fixed: the restore drill of a TimescaleDB backup kept in a bucket could fail because the test server starts slowly.
- A restore whose file arrives cut short now says why.

## 1.6.2 (2026-12-17)

- Fixed: the restore drill failed for TimescaleDB databases with background jobs.

## 1.6.1 (2026-12-17)

- Fixed: a database that runs its own image, such as TimescaleDB, is now restore-tested on that image instead of plain Postgres.

## 1.6.0 (2026-12-17)

- **Back up only an app's SQLite database.** Passify copies the file safely while the app runs, tests the copy, and restores it without touching the volume's other files. The panel finds the files and offers them.

## 1.5.0 (2026-12-16)

- **Move running services in.** A service can use Docker volumes and networks that already exist, and a compose stack can take over a running one under its own name.
- **Get a certificate before you switch a domain over.** Use Get certificate now on the service's domains, so a live site moves without a gap in HTTPS.
- **Private registries.** Logins are checked when you save them and used for every pull.
- **Deploy from CI with a limited token.** A deploy token can deploy only the services you pick.
- A registry that refuses a login now fails the deploy. Before, an old local copy could run instead.
- The installer can use other ports, and stops when something else already has them.

## 1.4.2 (2026-12-16)

- Static sites answer 404 for unknown paths, unless you turn on the single-page app option. Before, they could answer with the home page.
- Switching a service from an upload to a Git repository turns on deploy on push.

## 1.4.1 (2026-12-13)

This version is mostly about security. Update if you run projects of different people on one server.

- Services reach only their own environment, also across servers.
- Compose files are checked the way Docker reads them, which closes ways to reach the server.
- Read-only sign-ins no longer see compose files written in the panel or the alert webhook's address.
- Single sign-on sessions last 12 hours and end when the person's groups change.
- Scripts run by assistants have a memory limit, so they can't take Passify down.
- New command `passify update`.
- Fixed: the installer failed on servers without Docker.
- Fixed: a rollback could bring back settings that `passify.json` had replaced.

## 1.4.0 (2026-12-13)

- **Read-only access.** Give people, tokens and assistants a sign-in that can look but not change, with secret values hidden.
- **An environment that follows `passify.json` is managed by that file.** Its services change in the repository, not in the panel. Deploys, restarts, logs, backups and variables work as before.
- Shared Postgres, compose stacks and log history work for services on other servers.

## 1.3.1 (2026-12-13)

- Assistants can have secrets and key pairs made on the server, without ever seeing them.
- References to variables that don't exist are reported before a deploy.
- Uploads skip what `.gitignore` lists, and `.env` files.
- The overview says which databases and buckets have no backups.
- Projects are sorted by last change.
- Services made from Git deploy on push unless you turn it off.

## 1.3.0 (2026-12-13)

- **Shared Postgres.** Small apps can share one Postgres server, each with its own database and login, instead of running one each. It is the default for new Postgres databases.

## 1.2.2 (2026-12-13)

- Names that point at the server but belong to no service get an empty 404, so nobody can tell that Passify runs there.

## 1.2.1 (2026-12-13)

- Generated secrets can have a format and a length.
- `passify deploy <service> --dir <folder>` uploads a folder and deploys it.
- New buckets work with S3 clients that can't set a region.
- Services can shut down more gently, and the log says when one had to be stopped by force.
- Adding a domain from another Cloudflare account than the tunnel's shows a warning.

## 1.2.0 (2026-12-12)

- Deploy steps are easier to follow, also on a phone.
- Assistants connected over the web no longer time out on long deploys.

## 1.1.0 (2026-12-12)

- **Drop.** Drag a folder or a .zip into the panel and it becomes a website.
- **Static sites and compose stacks can run on other servers.** Moving a service warns about data that stays behind.
- Servers can be renamed, and servers on the same home network connect to each other directly.
- Security: apps can no longer reach the proxy's settings, other projects' databases or the server itself. A compose file that needs access to the server must be allowed in the panel.
- Security: previews leave secrets out unless you set them.

## 1.0.3 (2026-12-12)

- Platform addresses work through a Cloudflare Tunnel, and your own domains under the platform domain keep their DNS records.
- A static site without a domain gets an address by itself.

## 1.0.2 (2026-12-12)

- Assistants can create a service from a folder on your computer.
- Error messages and alerts are clearer.

## 1.0.1 (2026-12-12)

- **An update page** with the release, automatic updates and what's installed.
- Three new themes: Neon, Ivory and Lagoon.
- Assistants can deploy a folder from your computer.
- `passify domains` adds, lists and removes domains.

## 1.0.0 (2026-12-12)

- **Restore drills.** Every backup is restored into a throwaway container each week, and you get an alert when one doesn't come back.
- **Traffic.** Requests, errors, response times and visitors per service, with no tracking code.
- **Install with one command.**
- **Automatic updates**, only when the last restore drill passed and a fresh backup succeeded.
- A calmer panel: fewer tabs, search with Ctrl K, and settings in one place.
