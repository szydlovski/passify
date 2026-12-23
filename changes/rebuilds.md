# Faster rebuilds of apps without a Dockerfile

**Changed**

- Changing a variable no longer installs an app's packages again. A new value of
  an ordinary variable only restarts the app. A new variable, or one the build
  puts into the pages (such as `VITE_…`), builds the app but keeps its packages.
  Variables the package manager reads, such as `NPM_…`, still install again.
- The same goes for a Dockerfile that copies the whole folder: changed settings
  on the same commit reuse the build.
- Deploying again with nothing changed still builds the app anew, for sites that
  read their texts from elsewhere.

**Decisions**

- The first deploy after the update builds everything once more.
- An app whose build reads the new value of an ordinary variable needs **Rebuild
  from scratch**, as before. So does one whose packages read a new variable
  outside the package manager's own, such as `PUPPETEER_SKIP_DOWNLOAD`.

**Not tested**

- Railpack's own base images can't be downloaded where this was built. The test
  `TestE2ERailpackRebuilds` passed with its real build frontend on stand-in base
  images, for a Node app. It still has to run once where ghcr.io is reachable.

## Docker with the older image store

Railpack merges layers, and a Docker installed before version 29 and updated
since refuses that ("requested experimental feature mergeop has been
disabled"). Passify asks Docker which image store it has and, for the older
one, changes the plan so that Railpack copies the files instead. Checked with
Railpack 0.46.1's build frontend on a Docker 29 with the older store: the
untouched plan fails, the changed one builds and runs.
