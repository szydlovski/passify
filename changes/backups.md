# Backups in several places

**New**

- Copy backups to several places: S3 buckets, a NAS or server over **SFTP**, or a
  **mounted folder** (SMB, NFS). Add them under **Settings → Backups**.
- Every run shows for each place whether it has its copy. One place failing
  doesn't stop the others; the missing copy is sent when it's back.
- Keep copies by days, weeks and months, separately for each place.
- Give a service places of its own, on its Backups tab.
- Choose which copy a restore reads.
- The weekly restore drill also checks the copies in every place.
- Older runs: **Show older** on the Backups page.

**Changed**

- A run can now be **Copying** or **Copy missing**. The backup itself is made in
  both cases.
- One alert per place that takes no copies, once a day while it lasts, and one
  when it works again; before, every failed backup sent one.
- A scheduled backup that meets a running one starts right after it. Before, it
  could be skipped for the day.
- Copies on this server are counted per database or volume, not per run, so
  backing up one service often no longer pushes out another's last copy.
- A restore checks the whole download before it overwrites anything.
- A bucket that stops answering is given up after two minutes instead of six
  hours.
- A deleted service no longer leaves a backup job behind that fails every night.
- A backup that a restart cut short is marked as failed and sends the usual alert;
  it used to stay "running" for good.
- Being killed during a backup no longer leaves copies of databases on the
  disk: they are removed at the next start.
- Volumes are always read and restored on the server their service runs on, also
  external ones and those of compose stacks. A volume that doesn't exist fails
  the backup, and a backup without any files is never restored.
- Backup files of a name with a dash are called `…service~volume…`, so that no two
  services share a file name.
- A file that a place refuses no longer holds up the files after it.
- Copies of a service with keep rules of its own keep them when the service or
  its backup job is removed, or when it goes back to the usual places.
- Those rules, and the usual ones, also apply in a place no backup goes to any
  more: once a day, copies that are due leave and the newest three stay.
- An adopted database of a compose stack that can't be found fails the backup and
  sends the alert, unless the stack is stopped.
- A restore also checks files made by 1.6.4, and copies it has no room to keep:
  those are downloaded twice.
- After a storage location is pointed at another bucket, folder or server, only
  the copies found there count. Copies of a disk that was away all count again
  after the next restore drill, also when it is the only place. While no backup can
  be restored, drills fail.
- `restore-data -force` replaces files only once the whole archive is checked. It
  needs room for both.
- Backup settings saved at the same time no longer overwrite each other.
- Files removed while Passify backs itself up no longer fail that backup.
- The assistants' backups tool no longer fails while a backup runs.

**To do by hand:** if a service on another server uses an external volume, press
**Back up now** once after the update. Settings and history are taken over. To use a NAS,
follow "Try your NAS".

**Decisions**

- Places are served at the same time, not one after the other. The first one is
  only the one restores prefer.
- A place that is merely off doesn't fail a restore drill, so it doesn't hold up
  automatic updates. A missing or damaged copy does both.
- The three newest copies in a place always stay, whatever the rule.
- A folder on the server's own disk is refused unless you allow it.
- Buckets still need `https`, except on the server itself.
- Going back to 1.6.4 works: it sees the first bucket and the newest 60 runs, and
  keeps copies by the longest rule. Don't save storage settings there: 1.6.4
  doesn't know SFTP and folders and would drop them.

**Not tested**

- Real SMB and NFS mounts and real NAS devices. An SSH server, an SSH-mounted
  folder and an S3 server in containers stood in, also slow, full, cut off,
  stuck, read-only and unmounted.
- Single files over 5 GB in a bucket: most providers refuse them in one piece, as
  before. SFTP and folders have no such limit.
