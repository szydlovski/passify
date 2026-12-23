# Load tests and fault tests

Nothing here changes Passify itself. What the tests found is fixed in the notes of the parts it belongs to.

**New, for people who work on Passify**
- `scripts/stress/run.sh <passifyd> <scenario>` measures a fresh server: many services, 20 deploys at once, traffic during deploys, a year of history, a flooded log, idle databases, gigabytes of data backed up, restored and moved to another server, an unreachable second server, the panel in a browser on a fast and a slow connection, and a long run. With `--against <old passifyd>` it compares two builds in turns.
- `scripts/faults/run.sh <passifyd> [case]` kills Passify at every step of a deploy, restore, database upgrade, database move and more, and at six moments of a backup and an update. It also makes Docker hang, cuts the power, fills the disk and takes the second server away. Four more cases give the test server a small disk of its own and fill it around deploys, uploads with `passify up`, backups, database upgrades and images sent to a second server. After each it checks that Passify starts, sites answer, no data is lost and the next try works; after the kills also that nothing piles up.
- A test that fails when a page starts asking Docker something for every service.

**Measured, 1.6.4 against this version** (one cloud machine with 4 cores)
- With a second server that can't be reached, every page took about 4 seconds. Now it takes less than 0.1.
- With 100 services, the data of a project page arrives in 27 ms instead of 335, and with 20 readers at once in 0.5 seconds instead of 4.2.
- On a slow connection, a first visit shows something after 0.2 seconds instead of 5.3.
- A machine with 8 idle Postgres databases uses 5% of a core instead of 29%.
- During 20 deploys, a compose site lost 49 of about 7,300 requests on 1.6.4 and none now.
- A database and a volume of 5 GB each were backed up in 8 minutes and restored in about 1 minute each. Passify itself stayed below 70 MiB of memory.
- Moving a database or a volume of 5 GB to another server and back took 4 to 6 minutes each way, on one machine.

**Decisions**
- "Slower" means more than 20% and more than the difference between runs of the same build.
- These tests take minutes and need a quiet machine, so they run by hand, not on every push.

**Not tested**
- Stopping or restarting only Docker, because the test servers can't do that.
- Moves between servers on different networks: both test servers run on one machine.
