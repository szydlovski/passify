package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"passify/internal/sqlitefile"
)

// SQLiteFile is a SQLite database in one of a service's volumes.
type SQLiteFile struct {
	Path string `json:"path"` // within the volume
	Size int64  `json:"size"`
}

// onVolume picks the engine and Docker CLI environment of the server vol
// is on, with the helper image there.
func (e *Engine) onVolume(ctx context.Context, vol string) (context.Context, error) {
	x := e
	if id := e.volumeOwner(ctx, vol); id != "" {
		var err error
		if x, ctx, err = e.atCLI(ctx, id); err != nil {
			return nil, err
		}
	}
	return ctx, x.volumeHelper(ctx)
}

// findSQLite prints "<size> <path>" of the files that are SQLite databases
// by their first bytes, among those named like one.
const findSQLite = `cd /v && find . -xdev -maxdepth 6 -type f \( -iname '*.db' -o -iname '*.sqlite' -o -iname '*.sqlite3' -o -iname '*.db3' -o -iname '*.sqlitedb' \) | head -n 500 |
while IFS= read -r f; do [ "$(head -c 15 "$f" 2>/dev/null)" = "SQLite format 3" ] && echo "$(stat -c %s "$f") ${f#./}"; done; true`

// FindSQLite lists the SQLite databases in a Docker volume.
func (e *Engine) FindSQLite(ctx context.Context, vol string) ([]SQLiteFile, error) {
	ctx, err := e.onVolume(ctx, vol)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := runDocker(ctx, nil, &out, "run", "--rm", "--network", "none", "-v", vol+":/v:ro", volumeHelperImage, "sh", "-c", findSQLite); err != nil {
		return nil, err
	}
	files := []SQLiteFile{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		size, path, ok := strings.Cut(l, " ")
		if n, err := strconv.ParseInt(size, 10, 64); ok && err == nil {
			files = append(files, SQLiteFile{Path: path, Size: n})
		}
	}
	return files, nil
}

// DumpSQLite writes a gzipped, consistent copy of the SQLite database at
// path in a Docker volume to w, while the app uses it. SQLite's locks and
// shared memory only work on the app's own server, so this program is sent
// there and runs in a container with the volume. The mount is writable
// because readers take locks too; the database is opened read-only.
func (e *Engine) DumpSQLite(ctx context.Context, vol, path string, w io.Writer) error {
	ctx, err := e.onVolume(ctx, vol)
	if err != nil {
		return err
	}
	self, err := openSelf()
	if err != nil {
		return err
	}
	defer self.Close()
	err = runDocker(ctx, self, w, "run", "--rm", "-i", "--network", "none", "-v", vol+":/v", volumeHelperImage,
		"sh", "-c", `cat > /passifyd && chmod 700 /passifyd && exec /passifyd `+sqlitefile.DumpArg+` "/v/$1"`, "sh", path)
	if err != nil && strings.Contains(err.Error(), "Exec format error") {
		return errors.New("the app's server has another processor type than Passify's, so its SQLite databases can't be copied; back up the whole volume instead")
	}
	return err
}

// openSelf opens the running program, also after an update replaced it.
// Tests put a Linux build here.
var openSelf = func() (*os.File, error) {
	if f, err := os.Open("/proc/self/exe"); err == nil {
		return f, nil
	}
	p, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

// restoreSQLite puts the database on stdin in place of /v/$1, with the
// owner and mode of the file (or folder) that was there, and drops the old
// file's logs, which must never be replayed into another database.
const restoreSQLite = `set -e
f="/v/$1"; t="$f.passify-restore"; d="$(dirname "$f")"
mkdir -p "$d"; trap 'rm -f "$t"' EXIT
gzip -dc > "$t"
[ "$(head -c 15 "$t")" = "SQLite format 3" ] || { echo "not a SQLite database" >&2; exit 1; }
if [ -e "$f" ]; then chown "$(stat -c %u:%g "$f")" "$t"; chmod "$(stat -c %a "$f")" "$t"
else chown "$(stat -c %u:%g "$d")" "$t"; chmod 644 "$t"; fi
sync
rm -f "$f-wal" "$f-shm" "$f-journal"
mv "$t" "$f"`

// RestoreSQLite replaces one SQLite database in a Docker volume with the
// gzipped copy in r; the volume's other files stay. Nothing may be using
// the volume.
func (e *Engine) RestoreSQLite(ctx context.Context, vol, path string, r io.Reader) error {
	ctx, err := e.onVolume(ctx, vol)
	if err != nil {
		return err
	}
	if err := volumeFree(ctx, vol); err != nil {
		return err
	}
	if err := runDocker(ctx, r, io.Discard, "run", "--rm", "-i", "--network", "none", "-v", vol+":/v", volumeHelperImage,
		"sh", "-c", restoreSQLite, "sh", path); err != nil {
		return fmt.Errorf("restore %s: %w", path, err)
	}
	return nil
}
