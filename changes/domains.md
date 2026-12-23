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
- On a server that is itself a container on a shared host (LXC, OpenVZ), the metrics say that load, CPU and disk activity may include other customers.

- A sign-in to a protected domain counts for that host only. Under a wildcard domain, people sign in on each host once.
- A host by name keeps its own certificate when another service adds a wildcard domain that covers it.
- Header values of static sites are sent exactly as written.
- A compose stack that sets a network driver other than `bridge` on its `default` network, or names the bridge of a network, needs **Allow host access**, as other networks already did.

**To do by hand:** a stack that uses such a network needs **Allow host access** before its next deploy. Otherwise nothing.

**Decisions**
- A rollback keeps today's protection: going back to a revision from before a domain was protected doesn't open it.
- One visitor password per service, not per domain.
- `allow` works on top of `access`; `open` paths skip both.
- All entries of a service for one host need the same protection.
- Redirects are temporary unless marked permanent.
- The generated address has one protection for all its paths, the strictest.
- Strict HTTPS lasts a year and leaves subdomains out.
- On a preview its own protection counts instead of the domain's, address lists included. A preview without one keeps the domain's. Copies drop redirects and uptime checks.
- A one-shot container is one without a restart policy that exited with 0. A server without a restart policy that exits with 0 is taken for one too.

**Not tested**
- A shared host is recognized from the files LXC and OpenVZ leave; tried with copies of those files, not on such a server.
