# Two-server test

**Changed**

- For development: `scripts/e2e-fleet/fleet.sh` starts two real servers on one
  machine, and `scripts/e2e-fleet/run.sh` tests a stack spread over both while
  the link is cut and either side is frozen or killed.
