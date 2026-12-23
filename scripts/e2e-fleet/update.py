#!/usr/bin/env python3
"""Update an older Passify, full of things people have, to a new build and
check that nothing was lost.

  scripts/e2e-fleet/update.py <passifyd> <passify> [--from 1.6.4]

Starts the older release on two servers (fleet.sh), fills it with an app, a
static site, databases, a bucket, a compose stack, a service on the second
server, variables, tokens, settings and backups, then updates with
`passify update --file`. Afterwards everything the API showed before must
still be there and equal (new fields may appear), containers must not have
restarted, sites must not have missed a request, and the old backups must
restore. Last, the older release must still start on the updated data, since
that is what a rollback does.

Build passifyd with a release-like version (-X main.version=9.9.9), or the
second server doesn't follow the update. The release is downloaded once with
`gh`, or taken from --old-dir (passifyd and passify). KEEP=1 leaves the
servers running.
"""
import argparse, json, os, pathlib, re, shutil, subprocess, sys, tempfile, threading, time

HERE = pathlib.Path(__file__).resolve().parent
REPO = os.environ.get("PASSIFY_REPO", "szydlovski/passify")
IMAGES = ["nginx:alpine", "postgres:17-alpine", "redis:7-alpine", "dxflrs/garage:v2.6.0", "alpine:3"]
PROJECT = "kept"
STARTED = time.time()

ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
ap.add_argument("passifyd")
ap.add_argument("passify")
ap.add_argument("--from", dest="old", default="1.6.4", help="release to start from")
ap.add_argument("--old-dir", help="folder with that release's passifyd and passify")
args = ap.parse_args()

work = pathlib.Path(tempfile.mkdtemp())
env = dict(os.environ, FLEET=os.environ.get("FLEET", f"passify-update-{os.getpid()}"), PASSIFY_CONFIG=str(work / "cli.json"))
failed = []


def sh(*cmd, check=True, stdin=None, timeout=300):
    r = subprocess.run([str(c) for c in cmd], env=env, input=stdin, capture_output=True, text=True, timeout=timeout)
    if check and r.returncode:
        raise RuntimeError(f"{' '.join(map(str, cmd))[:200]}\n{r.stdout[-2000:]}{r.stderr[-2000:]}")
    return r.stdout


def fleet(*a, **k): return sh(HERE / "fleet.sh", *a, **k)
def step(s): print(f"\n▸ {s}  ({time.time() - STARTED:.0f}s)", flush=True)


def check(what, ok, detail=""):
    print(f"  {'✓' if ok else '✗'} {what}" + ("" if ok or not detail else f": {detail}"), flush=True)
    if not ok:
        failed.append(what)
    return ok


def until(seconds, fn):
    end = time.time() + seconds
    while True:
        try:
            v = fn()
            if v:
                return v
        except (RuntimeError, subprocess.TimeoutExpired, ValueError, KeyError):
            pass
        if time.time() > end:
            return None
        time.sleep(0.5)


def api(method, path, body=None, token=None, status=False):
    cmd = ["curl", "-sS", "--noproxy", "*", "--max-time", "60", "-X", method, "-w", "\n%{http_code}",
           "-H", f"Authorization: Bearer {token or env['PASSIFY_TOKEN']}", env["PASSIFY_SERVER"] + "/api/v1" + path]
    if body is not None:
        cmd += ["-H", "Content-Type: application/json", "--data-binary", "@-"]
    raw, _, code = sh(*cmd, stdin=None if body is None else json.dumps(body)).rpartition("\n")
    if status:
        return int(code)
    if int(code) >= 400:
        raise RuntimeError(f"{method} {path}: {code} {raw[:500]}")
    return json.loads(raw) if raw.strip() else None


def follow(answer):
    """Wait for the operation an API answer started."""
    op = (answer or {}).get("operation") or answer
    end = time.time() + 180
    while time.time() < end:
        cur = api("GET", f"/operations/{op['id']}")
        cur = cur.get("operation", cur)
        if cur["state"] not in ("running", "queued", "pending"):
            if cur["state"] != "succeeded":
                raise RuntimeError(f"{cur['kind']} of {cur.get('target')}: {cur['state']}: {cur.get('error')}")
            return cur
        time.sleep(0.3)
    raise RuntimeError(f"operation {op['id']} didn't end")


def page(host, path="/"):
    r = subprocess.run(["curl", "-sS", "--noproxy", "*", "--max-time", "5", "-H", f"Host: {host}", "-w", "\n%{http_code} %{errormsg}",
                        f"http://{env['MAIN_IP']}{path}"], capture_output=True, text=True)
    body, _, end = r.stdout.rpartition("\n")
    code, _, err = end.partition(" ")
    return code if code != "000" else err, body  # what curl said, when nothing answered


def ctr(service, server="main", all=False):
    out = fleet("exec", server, "docker", "ps", "-aq" if all else "-q", "--filter", f"label=dev.passify.service={ids[service]}").split()
    return out[0] if out else ""


def inside(service, cmd, server="main"):
    return fleet("exec", server, "docker", "exec", ctr(service, server), "sh", "-c", cmd).strip()


def psql(service, sql, db="$POSTGRES_DB"):
    return inside(service, f'psql -tA -U "$POSTGRES_USER" -d "{db}" -c "{sql}"')


def containers():
    """Every service container on both servers, with when it was started."""
    out = {}
    for s in ("main", "node2"):
        names = fleet("exec", s, "docker", "ps", "-q", "--filter", "label=dev.passify.service").split()
        if names:
            for line in fleet("exec", s, "docker", "inspect", "-f", "{{.Name}} {{.Id}} {{.State.StartedAt}}", *names).splitlines():
                name, rest = line.split(" ", 1)
                out[f"{s}{name}"] = rest
    return out


def bucket(method, data=None):
    """An object in the bucket, through its public address, with its keys."""
    key, secret, name = inside("web", 'echo "$S3_KEY $S3_SECRET $S3_BUCKET"').split()
    cmd = ["curl", "-sS", "--noproxy", "*", "--max-time", "10", "-X", method, "--resolve", f"files.kept.test:80:{env['MAIN_IP']}",
           "--aws-sigv4", "aws:amz:us-east-1:s3", "--user", f"{key}:{secret}", f"http://files.kept.test/{name}/object"]
    return sh(*cmd, *(["--data-binary", data, "-H", "Content-Type: text/plain"] if data else [])).strip()


def tenant(sql):
    """The shared database, asked from the other database's container."""
    url = inside("web", 'echo "$TENANT_URL"')
    return inside("db", f'psql -tA "{url}" -c "{sql}"')


# ---- what the API says, before and after ----

# What moves by itself, or says which version runs.
VOLATILE = re.compile(r"(^|\.)(version|cpu|memory|memoryBytes|size|sizes|lastSeen|reachedAt|handshake|uptime|stats|usage|now|next|nextRun|lastUsed|checkedAt|"
                      r"containers|containersRunning|images|lastUpdate|latest|release|updateAvailable|busy|status\.(since|health)|ip|expiresAt)(\.|$)")


def snapshot():
    paths = ["/projects", "/services", "/servers", "/routes", "/backups", "/backups/drills", "/deploy-tokens", "/registries", "/appearance",
             "/storage", "/system/alerts", "/system/traffic", "/system/platform-domain", "/system/ports", "/system/auto-update",
             "/system/shared-postgres", "/dns", "/operations?limit=200", "/auth/viewer-token",
             f"/projects/{PROJECT}", f"/projects/{PROJECT}/variables", f"/projects/{PROJECT}/environments/production/variables",
             f"/projects/{PROJECT}/environments/production/stack/export", f"/projects/{PROJECT}/activity"]
    for i in ids.values():
        paths += [f"/services/{i}{p}" for p in ("", "/deployments", "/revisions", "/env", "/databases", "/volumes", "/jobs", "/references", "/access", "/compose")]
    out = {}
    for p in paths:
        try:
            out[p] = api("GET", p)
        except RuntimeError as e:
            out[p] = {"error": re.search(r": (\d{3}) ", str(e)).group(1)}
    return out


def differences(old, new, path=""):
    if VOLATILE.search(path) or (isinstance(old, dict) and set(old) == {"error"}):
        return
    if isinstance(old, dict) and isinstance(new, dict):
        for k, v in old.items():
            p = f"{path}.{k}"
            if k in new:
                yield from differences(v, new[k], p)
            elif v not in (None, "", [], {}, False, 0) and not VOLATILE.search(p):
                yield f"{p} is gone (was {json.dumps(v)[:120]})"
    elif isinstance(old, list) and isinstance(new, list):
        key = next((k for k in ("id", "serviceId", "name", "revision", "host") if old and all(isinstance(x, dict) and k in x for x in old + new)
                    and len({str(x[k]) for x in old}) == len(old)), None)
        if key:
            have = {str(x[key]): x for x in new}
            for x in old:
                k = str(x[key])
                if k in have:
                    yield from differences(x, have[k], f"{path}[{k}]")
                else:
                    yield f"{path}[{k}] is gone"
        elif len(new) < len(old):
            yield f"{path} has {len(new)} entries, had {len(old)}"
        else:
            for i, x in enumerate(old):
                yield from differences(x, new[i], f"{path}[{i}]")
    elif old != new and old not in (None, "", [], {}):
        yield f"{path}: {json.dumps(old)[:120]} → {json.dumps(new)[:120]}"


# ---- the run ----

def release(version):
    if args.old_dir:
        return pathlib.Path(args.old_dir)
    d = work / "old"
    d.mkdir()
    assets = json.loads(sh("gh", "api", f"repos/{REPO}/releases/tags/v{version}"))["assets"]
    for name in ("passifyd", "passify"):
        a = next(x for x in assets if x["name"] == f"{name}-linux-amd64")
        with open(d / name, "wb") as f:
            subprocess.run(["gh", "api", "-H", "Accept: application/octet-stream", f"repos/{REPO}/releases/assets/{a['id']}"], stdout=f, check=True)
        (d / name).chmod(0o755)
    return d


def create(name, spec, deploy=True, **more):
    a = api("POST", "/services", {"project": PROJECT, "name": name, "spec": spec, "deploy": deploy, **more})
    ids[name] = next(s["id"] for s in api("GET", "/services") if s["name"] == name)
    if deploy:
        follow(a)


def fill(cli):
    api("POST", "/projects", {"name": PROJECT})
    api("PUT", f"/projects/{PROJECT}/variables", {"values": {"production": {"SHARED": "shared-kept", "API_SECRET": "s3cr3t-kept"}}})
    create("db", {"kind": "database", "database": {"engine": "postgres", "version": "17-alpine"}})
    create("cache", {"kind": "database", "database": {"engine": "redis", "version": "7-alpine"}})
    create("tenant", {"kind": "database", "database": {"engine": "postgres", "shared": True}})
    create("files", {"kind": "bucket", "bucket": {}, "domains": [{"host": "files.kept.test", "port": 3900, "https": False}]})

    app = work / "app"
    app.mkdir()
    (app / "Dockerfile").write_text("FROM nginx:alpine\nCOPY index.html /usr/share/nginx/html/\n")
    (app / "index.html").write_text("web-one")
    create("web", {"kind": "app", "build": {"builder": "dockerfile"},
                   "env": {"DATABASE_URL": "${{db.url}}", "GREETING": "${{env.SHARED}}", "PLAIN": "plain-kept",
                           "TENANT_URL": "${{tenant.url}}", "S3_KEY": "${{files.accessKeyId}}", "S3_SECRET": "${{files.secretAccessKey}}",
                           "S3_BUCKET": "${{files.bucket}}"},
                   "volumes": [{"name": "data", "target": "/data"}], "limits": {"memory": 128},
                   "cron": [{"name": "tick", "schedule": "0 3 * * *", "command": "date >> /data/ticks"}],
                   "domains": [{"host": "web.kept.test", "port": 80, "https": False}]}, deploy=False, upload=True)
    sh(cli, "deploy", f"{PROJECT}.production.web", "--dir", app)
    (app / "index.html").write_text("web-two")
    sh(cli, "deploy", f"{PROJECT}.production.web", "--dir", app)
    site = work / "site"
    site.mkdir()
    (site / "index.html").write_text("site-kept")
    create("site", {"kind": "static", "build": {"builder": "none"}, "domains": [{"host": "site.kept.test", "https": False}]}, deploy=False, upload=True)
    sh(cli, "deploy", f"{PROJECT}.production.site", "--dir", site)
    create("stack", {"kind": "compose", "compose": {"inline":
           "services:\n  front:\n    image: nginx:alpine\n    volumes: [pages:/usr/share/nginx/html]\nvolumes:\n  pages: {}\n"},
           "domains": [{"host": "stack.kept.test", "port": 80, "target": "front", "https": False}]})
    create("away", {"kind": "app", "image": "nginx:alpine", "server": "node2", "volumes": [{"name": "data", "target": "/usr/share/nginx/html"}],
                    "domains": [{"host": "away.kept.test", "port": 80, "https": False}]})
    create("asleep", {"kind": "app", "image": "nginx:alpine", "domains": [{"host": "asleep.kept.test", "port": 80, "https": False}]})
    follow(api("POST", f"/services/{ids['asleep']}/stop"))

    psql("db", "create table t(v text); insert into t values ('row-kept')")
    tenant("create table t(v text); insert into t values ('tenant-kept')")
    bucket("PUT", "object-kept")
    inside("cache", 'redis-cli ${REDIS_PASSWORD:+-a "$REDIS_PASSWORD"} set k redis-kept')
    inside("web", "echo volume-kept > /data/file")
    inside("away", "echo away-kept > /usr/share/nginx/html/index.html", "node2")
    fleet("exec", "main", "docker", "exec", ctr("stack"), "sh", "-c", "echo stack-kept > /usr/share/nginx/html/index.html")

    if api("GET", "/auth/viewer-token", status=True) == 200:  # since 1.4
        tokens["viewer"] = api("POST", "/auth/viewer-token")["token"]
    if api("GET", "/deploy-tokens", status=True) == 200:  # since 1.5
        tokens["ci"] = api("POST", "/deploy-tokens", {"name": "ci", "services": [f"{PROJECT}.production.web"]})["token"]
    api("PUT", "/system/alerts", {"failedOperations": True, "diskFreePercent": 23, "cpuPercent": 91, "memoryPercent": 92, "restarts": True, "webhookUrl": "http://127.0.0.1:9/alert"})
    api("PUT", "/backups/system", {"enabled": True, "hour": 4, "keepLocal": 5, "keepDays": 20, "storage": ""})
    api("PUT", "/backups/apps", {"local": True, "keepLocal": 6, "keepDays": 21, "storage": ""})
    api("PUT", "/backups/drills", {"enabled": True, "weekday": 3, "hour": 6})
    # 1.6 and older know one place for backups; its settings must carry over.
    # They back up a bucket as its volume. Newer ones read its files, but keep
    # what was chosen before.
    bucket_volumes = next(x for x in api("GET", "/backups")["apps"]["services"] if x["serviceId"] == ids["files"])["volumes"]
    for name, what in (("db", {"databases": ["db"]}), ("web", {"volumes": ["data"]}), ("files", {"volumes": bucket_volumes})):
        api("PUT", f"/backups/apps/services/{ids[name]}", {"enabled": True, "hour": 2, **what})
    for kind in ("system", "apps"):
        backup(kind)


def backup(kind):
    before = {r["id"] for r in api("GET", "/backups")[kind]["runs"]}
    api("POST", "/backups/run", {"kind": kind})
    run = until(90, lambda: next((r for r in api("GET", "/backups")[kind]["runs"] if r["id"] not in before and r["state"] != "running"), None))
    if not run or run["state"] != "succeeded":
        raise RuntimeError(f"{kind} backup: {run}")
    return run


def data_kept():
    """What services answer and hold, as (what, right or wrong, detail)."""
    for host, text in (("web", "web-two"), ("site", "site-kept"), ("stack", "stack-kept"), ("away", "away-kept")):
        got = until(20, lambda: page(f"{host}.kept.test")[1].strip() == text)
        yield f"{host} answers with its content", bool(got), str(page(f"{host}.kept.test"))[:200]
    yield "the database has its row", psql("db", "select v from t") == "row-kept", ""
    yield "the shared database has its row", tenant("select v from t") == "tenant-kept", ""
    got = bucket("GET")
    yield "the bucket has its object", got == "object-kept", got[:200]
    yield "Redis has its key", "redis-kept" in inside("cache", 'redis-cli ${REDIS_PASSWORD:+-a "$REDIS_PASSWORD"} get k 2>/dev/null'), ""
    yield "the volume has its file", inside("web", "cat /data/file") == "volume-kept", ""
    got = inside("web", 'echo "$GREETING $PLAIN"; nc -z -w3 db 5432 && echo db')
    yield "variables reach the app, and so does the database", got.split() == ["shared-kept", "plain-kept", "db"], got


class Watch(threading.Thread):
    """Asks for pages without a pause and keeps what wasn't a 200."""
    def __init__(self, *hosts):
        super().__init__(daemon=True)
        self.hosts, self.bad, self.asked, self.on, self.began = hosts, [], 0, True, time.time()

    def run(self):
        while self.on:
            for h in self.hosts:
                code, _ = page(h)
                self.asked += 1
                if code != "200":
                    self.bad.append(f"{h} after {time.time() - self.began:.1f}s: {code}")

    def stop(self):
        self.on = False
        self.join()
        return self.bad


ids, tokens = {}, {}
code = 1
try:
    old = release(args.old)
    new_version = sh(args.passifyd, "--version").strip()
    step(f"Starting {args.old} on two servers, to update to {new_version}")
    fleet("up", old / "passifyd", *IMAGES)
    for k, v in re.findall(r"(\w+)=(\S+)", fleet("env").replace('"', "")):
        if k in ("PASSIFY_SERVER", "PASSIFY_TOKEN", "MAIN", "NODE", "MAIN_IP", "NODE_IP"):
            env[k] = v
    step("Filling it")
    fill(old / "passify")
    for c in data_kept():
        if not c[1]:
            raise RuntimeError(f"before the update: {c}")
    before, ran = snapshot(), containers()

    step(f"Updating to {new_version} with passify update --file")
    watch = Watch("web.kept.test", "site.kept.test", "stack.kept.test")
    watch.start()
    began = int(time.time())
    sh(args.passify, "update", "--file", args.passifyd)
    time.sleep(2)  # the watch sees the first seconds of the new version too
    bad = watch.stop()
    if tuple(map(int, args.old.split("."))) < (1, 4, 1) and len(bad) == 1 and "timed out" in bad[0]:
        # Containers leave the network every app once shared (1.4.1): a
        # request under way at that moment stalls, once.
        print(f"  – one request stalled while containers left the shared network: {bad.pop()}")
    elif len(bad) == 1 and ("reset by peer" in bad[0] or "Empty reply" in bad[0]):
        # The new version loads its own proxy settings once, and Caddy can
        # close a connection it is just taking when it loads some.
        print(f"  – one connection cut while Caddy loaded its new settings: {bad.pop()}")
    check(f"runs {new_version}", api("GET", "/system")["version"] == new_version)
    if not check(f"no failed request during the update ({watch.asked} asked)", not bad, ", ".join(bad[:10])):
        print("      what Docker did meanwhile:")
        for line in fleet("exec", "main", "docker", "events", "--since", str(began), "--until", str(int(time.time())), "--filter", "type=network",
                          "--filter", "type=container", "--format", "{{.Time}} {{.Type}} {{.Action}} {{.Actor.Attributes.name}} {{.Actor.Attributes.container}}").splitlines():
            if " exec_" not in line:
                print("      " + line[:160])
    check("the update is recorded as done", (api("GET", "/system").get("lastUpdate") or {}).get("state") == "done")
    follows = until(90, lambda: next(s for s in api("GET", "/servers") if s["name"] == "node2").get("version") == new_version)
    if not check("the second server follows", bool(follows)):
        print("── node2's log ──\n" + "\n".join(fleet("logs", "node2", check=False).splitlines()[-40:]))
    fleet("mesh-up", "90")

    step("Comparing")
    now = containers()
    moved = [n for n, c in ran.items() if now.get(n) != c]
    check(f"no service container restarted ({len(ran)})", not moved, ", ".join(moved))
    diffs = list(differences(before, snapshot()))
    check(f"the API still shows everything it did ({len(before)} answers)", not diffs, f"{len(diffs)} differences")
    for d in diffs[:40]:
        print("      " + d)
    for c in data_kept():
        check(*c)
    if "viewer" in tokens:
        check("the read-only token still reads", api("GET", "/services", token=tokens["viewer"], status=True) == 200)
        check("the read-only token still can't write", api("POST", f"/services/{ids['web']}/restart", token=tokens["viewer"], status=True) == 403)

    step("Using what the older version made")
    run = next(r for r in before["/backups"]["apps"]["runs"] if r["state"] == "succeeded")
    dump = next(i for i in run["items"] if i.get("database"))
    vol = next(i for i in run["items"] if i.get("volume") and i["serviceId"] == ids["web"])
    follow(api("POST", "/backups/restore", {"run": run["id"], "file": dump["name"], "service": ids["db"], "database": "restored", "newDatabase": True}))
    check("its database backup restores", psql("db", "select v from t", "restored") == "row-kept")
    inside("web", "echo changed > /data/file")
    follow(api("POST", f"/services/{ids['web']}/stop"))
    follow(api("POST", "/backups/restore", {"run": run["id"], "file": vol["name"], "service": ids["web"], "volume": "data"}))
    follow(api("POST", f"/services/{ids['web']}/start"))
    follow(api("POST", f"/services/{ids['asleep']}/start"))
    check("a service stopped before the update starts", bool(until(20, lambda: page("asleep.kept.test")[0] == "200")))
    check("its volume backup restores", inside("web", "cat /data/file") == "volume-kept")
    had = {d["id"] for d in (api("GET", "/backups/drills").get("drills") or [])}
    api("POST", "/backups/drills/run")
    drill = until(120, lambda: next((d for d in api("GET", "/backups/drills")["drills"] if d["id"] not in had and d["state"] != "running"), None))
    check("a restore drill of its backups passes", bool(drill) and drill["state"] in ("passed", "succeeded"), json.dumps(drill)[:400])
    for name in ("web", "site", "db", "cache", "files", "stack", "away"):
        try:
            follow(api("POST", f"/services/{ids[name]}/deploy"))
            check(f"{name} deploys again", True)
        except RuntimeError as e:
            check(f"{name} deploys again", False, str(e)[-300:])
    seen = api("GET", "/operations?limit=1")
    if "ci" in tokens:
        check("the CI token still deploys", api("POST", f"/services/{ids['web']}/deploy", token=tokens["ci"], status=True) < 300)
        until(20, lambda: api("GET", "/operations?limit=1") != seen)
    until(60, lambda: all(o["state"] not in ("running", "queued", "pending") for o in api("GET", "/operations?limit=5")))
    until(20, lambda: ctr("web"))
    for c in data_kept():
        check(c[0] + " after deploying again", *c[1:])

    step(f"Going back to {args.old}, as a rollback does")
    fleet("swap", "main", old / "passifyd")
    check(f"{args.old} starts on the updated data", api("GET", "/system")["version"] == args.old)
    check("and lists every service", {s["id"] for s in api("GET", "/services")} >= set(ids.values()))
    check("and the app answers", bool(until(20, lambda: page("web.kept.test")[1].strip() == "web-two")))
    code = 1 if failed else 0
except Exception as e:  # a broken setup must still show the logs
    failed.append(f"stopped: {e}")
finally:
    if failed:
        print("\n── main's log ──\n" + "\n".join(fleet("logs", "main", check=False).splitlines()[-40:]))
        code = 1
    if os.environ.get("KEEP") == "1":
        print(f"Kept: FLEET={env['FLEET']} {HERE}/fleet.sh env|down")
    else:
        fleet("down", check=False)
    shutil.rmtree(work, ignore_errors=True)
print(f"\n{'✓ Update test passed' if code == 0 else '✗ Failed'} in {time.time() - STARTED:.0f}s")
for f in failed:
    print("  - " + f)
sys.exit(code)
