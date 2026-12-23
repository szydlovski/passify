# Load tests and fault tests

Nothing here changes Passify itself. What the tests found is fixed in the notes of the parts it belongs to.

**New, for people who work on Passify**
- `scripts/stress/run.sh <passifyd> <scenario>` measures a fresh server: many services, 20 deploys at once, traffic during deploys, a year of history, a flooded log, idle databases, an unreachable second server, the panel in a browser on a fast and a slow connection, and a long run. With `--against <old passifyd>` it compares two builds in turns.
- `scripts/faults/run.sh <passifyd> [case]` kills Passify at every step of a deploy, backup, restore, database upgrade, database move, update and more, stops Docker, fills the disk and takes the second server away. After each it checks that Passify starts, sites answer or are shown as down, no data is lost, nothing piles up, and the next try works.
- A test that fails when a page starts asking Docker something for every service.

**Measured, 1.6.4 against this version** (one cloud machine with 4 cores)
- With a second server that can't be reached, every page took about 4 seconds. Now it takes less than 0.1.
- With 100 services, a page shows its content in 0.1 to 0.4 seconds in both.

**Decisions**
- "Slower" means more than 20% and more than the difference between runs of the same build.
- These tests take minutes and need a quiet machine, so they run by hand, not on every push.

**Not tested**
- Backing up and moving 5 GB of data, a second server that is gone for an hour, and moving a service with its data.
