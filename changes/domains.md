# Domains: redirects, protection, headers

**New**
- Send a domain to another one, with the same path and query. **Add www and redirect it** does the usual case in one click.
- Protect any domain with a password or a Passify sign-in, limit it to some addresses, and keep paths such as `/api/webhooks` open. The service's generated address is protected too.
- Response headers per domain, and one switch for strict HTTPS.
- All of it is under **Options** on the Domains tab, in `passify domains add|set`, in the MCP tools and in `passify.json`. The password is set with `passify domains password` or in the panel, never in the file.

**Changed**
- A protected preview now answers 503 while Passify can't check visitors. Before, it could be open during that time.
- `passify.json` refuses unknown fields inside `domains`, because a misspelled `access` would leave a domain open.
- A domain listed by name now always wins over a wildcard that covers it. Before, `*.example.com` could answer for `app.example.com`.
- A compose stack whose one-shot container (a migration, say) finished well shows **Running** instead of partly running. A container with a restart policy that was stopped by hand still counts as missing.
- A compose file that Docker Compose only warns about (an old `version` line, a variable without a value) deploys, and so does one with a variable where Compose checks the value (`pull_policy: ${X:-always}`, `include`, `extends`). Before, the warning made the deploy fail.
- On a server that is itself a container on a shared host (LXC, OpenVZ), the metrics say that load, CPU and disk activity may include other customers.

- A sign-in to a protected domain counts for that host only. Under a wildcard domain, people sign in on each host once.
- A host by name keeps its own certificate when another service adds a wildcard domain that covers it.
- A Passify sign-in on a domain or preview ends with the panel sign-in behind it: signing out, **Sign out everywhere**, a removed read-only token or a replaced API token. A new preview password signs visitors out as well.
- Plain HTTP always goes to HTTPS on a host served over HTTPS. Before, a wildcard could answer instead, and with only generated addresses the answer was 404.
- Where services share a host, the longest path that matches wins, also for a service that lists several.
- Open websockets survive changes to other services, for up to an hour each time.
- A rollback is refused when another service or the panel has taken one of its hosts since. A host counts as taken until the service that gives it up is deployed, and the panel always answers on its own.
- `PASSIFY_TRUSTED_PROXIES` covers domains too: with another proxy in front, `allow` and the apps see the visitor's address.
- Services no longer receive the cookies Passify sets on a protected host.
- Wrong passwords count per network for IPv6 (/64). A dot at the end of a host name is dropped.
- `passify domains add|set|remove` shows the warnings the panel shows, such as a password that isn't set yet.
- `passify stack plan` and `passify up --plan` list every problem and exit with an error when the file can't be applied.
- Header values of static sites are sent exactly as written.
- More of a compose file needs **Allow host access** now, because it reaches past the stack, also in `pre_start` containers and `jobs` (a volume, network, secret or config that only they use counts too, because Docker Compose doesn't treat it as the stack's own): a network driver other than `bridge` on the `default` network too, a bridge by name, another stack's network as `network_mode`, a subnet that is public or in use by the server, `provider`, privileged hooks, a GPU or another reserved device, `runtime`, any `security_opt` except `no-new-privileges`, and builds that are privileged, use the server's network, or read or write files outside the checkout.

- A stack without **Allow host access** can't write to what its next deploy reads. Refused: a writable mount of the compose file's own folder (`./:/app`) or of `.git`, and mounts, builds, variable, label, secret and config files inside another folder it mounts writable. `./data:/data` is fine.
- When a stack mounts folders of its checkout writable, the file that was checked is kept as one copy, and deploys and later commands use that.
- Each deploy of a Git stack resets its checkout's `.git`: hooks and settings go, the history stays.
- On Docker Compose 2.35 to 5.0, `include` or `extends` with a variable in the path is still refused: those versions don't say which files it names.
- A stack on another server is refused when a mount, a secret or a config of it leads through a link in its folder there.
- A deploy removes the stopped containers of services that left the stack, or whose profile is off, when they could write to its folder. Their data stays.
- An upload, an update from Git or a copy to another server never follows a link that the stack left in its folder.

**To do by hand:** a stack that mounts its own folder writable (`./:/app`) needs `:ro`, a folder inside it, or **Allow host access**. If it runs now, stop it before that deploy, unless you allow host access. Visitors of protected previews sign in once more. If another proxy runs in front of Passify, set `PASSIFY_TRUSTED_PROXIES` to its address. A stack that uses one of these needs **Allow host access** on its Compose tab before its next deploy; the error names what it found. Otherwise nothing.

**Decisions**
- `logging`, `sysctls`, `external_links` and `group_add` in a compose file stay allowed: alone they don't reach the server, and ordinary stacks use them.
- A rollback keeps today's protection: going back to a revision from before a domain was protected doesn't open it.
- One visitor password per service, not per domain.
- A wildcard domain's sign-in leaves out a host that another service has by name, even if that service only takes some of its paths. To protect the rest of such a host, list it by name.
- `allow` works on top of `access`; `open` paths skip both.
- All entries of a service for one host need the same protection, and the same `https` while they are protected.
- Redirects are temporary unless marked permanent.
- The generated address has one protection for all its paths, the strictest.
- Strict HTTPS lasts a year and leaves subdomains out.
- On a preview its own protection counts instead of the domain's, address lists included. A preview without one keeps the domain's. Copies drop redirects and uptime checks.
- A one-shot container is one without a restart policy that exited with 0. A server without a restart policy that exits with 0 is taken for one too.

- After a change of protection, websockets that are already open stay open for up to an hour.
- The cookie of the uptime check is only good for the checked host, for a minute.

**Not tested**
- Visitors over IPv6. Docker may hand their connections to the proxy with its own address; `allow` can't tell them apart then.
- A shared host is recognized from the files LXC and OpenVZ leave; tried with copies of those files, not on such a server.
