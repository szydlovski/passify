---
title: Try your NAS
description: Ten minutes to check that backups reach your NAS and come back.
---

About ten minutes, in the panel. What each place is and does is under [Backups](/docs/backups/#storage-locations). Every existing backup keeps going where it
goes now until the last step.

**You need:** SFTP turned on on the NAS and a user just for backups; or a share
of it already mounted on the server.

1. **Add the NAS.** **Settings → Backups → Add location**.
   - *SFTP:* enter host, port, user, password or key, and a folder such as
     `backups/passify`. Press **Test**, compare the fingerprint with the one the
     NAS shows, press **Yes, trust it**, then **Test** again.
   - *Mounted folder:* enter its path, such as `/mnt/nas/passify`, and press
     **Test**.
   - "It works" appears. Press **Check and save**.
2. **Use it for one small service.** Open the service's **Backups** tab, untick
   **Copy to the usual places**, and make the NAS first and your current storage
   second. **Save**.
3. **Press Back up now.** Under **Where**, both places get a ✓.
4. **Restore from the NAS.** Best into a new service: create an empty database
   of the same kind and version, then press **Restore…** on the run, pick the NAS
   under **From** and the new service under **Into**. The log says "reading the
   copy from" and the name of your NAS. Look at the data, then delete the new
   service.
5. **Turn the NAS off** (or unmount the share) and press **Back up now**. The
   run says **Copy missing**: ✕ at the NAS, ✓ at the other place. One alert
   arrives, if alerts are set up. A NAS that vanishes without a word can take a
   few minutes to be noticed.
6. **Turn it on again** (and mount the share). Press **Try now**, or wait up to
   an hour. The ✕ becomes a ✓ and a second message says it's back.
7. **Only then switch the rest:** **Settings → Backups**, under Passify's own
   backup and under app backups.

If a step doesn't do what it says here, stop and note the message on the screen:
your backups still go to the old place.

Good to know:

- Not tested by Passify itself: real SMB and NFS mounts, and any particular NAS
  model. Steps 3 to 6 are that test.
- If the NAS puts its disks to sleep, the first copy of the day just takes a bit
  longer.
