package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"passify/internal/ops"
	"passify/internal/spec"
)

// Copying everything a database server holds into another one of the same
// engine: the accounts, then every database, streamed from one to the
// other through the engine's own tools. Afterwards both are asked what
// they hold, and any difference fails the copy. The source is only read.

// dbEnd is one side of a copy: a running container and how to log in.
// The two can be on different servers.
type dbEnd struct {
	x   *Engine
	ctr string
	d   *spec.DB
}

func (s dbEnd) exec(ctx context.Context, env map[string]string, stdin io.Reader, stdout io.Writer, script string) error {
	ctx, err := s.x.withCLI(ctx)
	if err != nil {
		return err
	}
	return dockerExec(ctx, s.ctr, env, stdin, stdout, script)
}

// lines runs a script and returns what it prints, line by line.
func (s dbEnd) lines(ctx context.Context, env map[string]string, stdin, script string) ([]string, error) {
	var in io.Reader
	if stdin != "" {
		in = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	if err := s.exec(ctx, env, in, &out, script); err != nil {
		return nil, err
	}
	var ls []string
	for _, l := range strings.Split(out.String(), "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			ls = append(ls, l)
		}
	}
	return ls, nil
}

// pipe streams what a script prints on one side into a script on the
// other. Either failing fails both.
func pipe(ctx context.Context, from dbEnd, fromEnv map[string]string, dump string, to dbEnd, toEnv map[string]string, load string, log io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, w := io.Pipe()
	dumped := make(chan error, 1)
	go func() {
		err := from.exec(ctx, fromEnv, nil, w, dump)
		if err != nil {
			err = fmt.Errorf("dump: %w", err)
		}
		_ = w.CloseWithError(err)
		dumped <- err
	}()
	err := to.exec(ctx, toEnv, r, log, load)
	_ = r.CloseWithError(errors.New("the restore ended"))
	if err != nil {
		cancel()
	}
	if derr := <-dumped; derr != nil && (err == nil || strings.Contains(err.Error(), derr.Error())) {
		return derr
	}
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	return nil
}

// dbInventory is what a server holds: "db.table public.users" → "42".
type dbInventory map[string]string

func (a dbInventory) differences(b dbInventory) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		x, inA := a[k]
		y, inB := b[k]
		switch {
		case !inB:
			out = append(out, k+" is missing in the copy")
		case !inA:
			out = append(out, k+" is only in the copy")
		case x != y:
			out = append(out, fmt.Sprintf("%s: %s in the original, %s in the copy", k, x, y))
		}
	}
	return out
}

// summary says how much was compared.
func (a dbInventory) summary() string {
	tables, dbs := 0, map[string]bool{}
	var rows int64
	for k, v := range a {
		db, rest, _ := strings.Cut(k, "\t")
		if db != "" {
			dbs[db] = true
		}
		if strings.HasPrefix(rest, "table ") {
			var n int64
			_, _ = fmt.Sscan(v, &n)
			tables++
			rows += n
		}
	}
	return fmt.Sprintf("%d databases, %d tables, %s rows", len(dbs), tables, commas(rows))
}

// afterCopy changes a copy before it is compared (tests).
var afterCopy func(context.Context, dbEnd)

// copyDatabases copies everything from one server to another empty one of
// the same engine, and compares the two.
func copyDatabases(ctx context.Context, rep *ops.Reporter, from, to dbEnd) error {
	var copyAll func(context.Context, *ops.Reporter, dbEnd, dbEnd) error
	var take func(context.Context, dbEnd) (dbInventory, error)
	switch from.d.Engine {
	case spec.EngineMySQL, spec.EngineMariaDB:
		copyAll, take = copyMySQL, mysqlInventory
	case spec.EnginePostgres:
		copyAll, take = copyPG, pgInventory
	default:
		return fmt.Errorf("%s can't be copied this way", from.d.EngineName())
	}
	if err := copyAll(ctx, rep, from, to); err != nil {
		return err
	}
	if afterCopy != nil {
		afterCopy(ctx, to)
	}
	rep.Step("Compare")
	a, err := take(ctx, from)
	if err != nil {
		return fmt.Errorf("count the original: %w", err)
	}
	b, err := take(ctx, to)
	if err != nil {
		return fmt.Errorf("count the copy: %w", err)
	}
	if diff := a.differences(b); len(diff) > 0 {
		for i, d := range diff {
			if i == 20 {
				rep.Logf("… and %d more", len(diff)-i)
				break
			}
			rep.Logf("%s", strings.ReplaceAll(d, "\t", ": "))
		}
		return fmt.Errorf("the copy differs from the original in %d place(s)", len(diff))
	}
	rep.Logf("the copy holds the same: %s", a.summary())
	copySettings(ctx, rep, from, to)
	return nil
}

// ---- server settings ----

// Settings people changed inside the server (ALTER SYSTEM, SET PERSIST, or
// an edited postgresql.conf) live in the data folder. They are carried over
// one by one; what the new version doesn't take is said in the log. The
// spec's own command line comes along anyway.
func copySettings(ctx context.Context, rep *ops.Reporter, from, to dbEnd) {
	var kept, lost []string
	var err error
	switch from.d.Engine {
	case spec.EnginePostgres:
		kept, lost, err = pgSettings(ctx, from, to)
	case spec.EngineMySQL:
		kept, lost, err = mysqlSettings(ctx, from, to)
	}
	if len(kept) > 0 {
		rep.Logf("copied server settings: %s", strings.Join(kept, ", "))
	}
	if len(lost) > 0 {
		rep.Logf("server settings that were not copied, set them again if you need them: %s", strings.Join(lost, ", "))
	}
	if err != nil {
		rep.Logf("could not compare the server settings, check the ones you changed: %v", err)
	}
}

// pgOwnSettings lists settings that come from the files in the data folder.
// Paths and certificates point at files that aren't copied; locales are the
// image's.
const pgOwnSettings = `SELECT name || E'\t' || replace(setting, E'\n', ' ') FROM pg_settings WHERE source = 'configuration file' AND name !~ '^lc_' ORDER BY name;`

// These take a list whose parts are quoted one by one.
var pgListSettings = []string{"shared_preload_libraries", "session_preload_libraries", "local_preload_libraries", "search_path", "temp_tablespaces", "unix_socket_directories"}

func pgSettings(ctx context.Context, from, to dbEnd) (kept, lost []string, err error) {
	read := func(s dbEnd) (map[string]string, error) {
		ls, err := s.lines(ctx, pgEnv(s.d, "template1"), pgOwnSettings, pgQuery)
		m := map[string]string{}
		for _, l := range ls {
			name, v, _ := strings.Cut(l, "\t")
			m[name] = v
		}
		return m, err
	}
	was, err := read(from)
	if err != nil {
		return nil, nil, err
	}
	is, err := read(to)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(was)) {
		v := was[name]
		if have, ok := is[name]; ok && have == v {
			continue
		}
		if strings.HasPrefix(name, "ssl") || strings.HasSuffix(name, "_file") {
			lost = append(lost, name)
			continue
		}
		parts := []string{v}
		if slices.Contains(pgListSettings, name) && v != "" {
			parts = strings.Split(v, ",")
		}
		for i, p := range parts {
			parts[i] = "'" + strings.ReplaceAll(strings.Trim(strings.TrimSpace(p), `"`), "'", "''") + "'"
		}
		if _, err := to.lines(ctx, pgEnv(to.d, "template1"), "ALTER SYSTEM SET "+name+" = "+strings.Join(parts, ", ")+";", pgQuery); err != nil {
			lost = append(lost, name)
			continue
		}
		kept = append(kept, name)
	}
	const rules = `SELECT concat_ws(' ', type, database, user_name, address, netmask, auth_method, options) FROM pg_hba_file_rules ORDER BY line_number;`
	a, err := from.lines(ctx, pgEnv(from.d, "template1"), rules, pgQuery)
	if err != nil {
		return kept, lost, err
	}
	b, err := to.lines(ctx, pgEnv(to.d, "template1"), rules, pgQuery)
	if err != nil {
		return kept, lost, err
	}
	if !slices.Equal(a, b) {
		lost = append(lost, "access rules (pg_hba.conf)")
	}
	return kept, lost, nil
}

var plainNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func mysqlSettings(ctx context.Context, from, to dbEnd) (kept, lost []string, err error) {
	ls, err := from.lines(ctx, mysqlEnv(from.d), "SELECT VARIABLE_NAME, VARIABLE_VALUE FROM performance_schema.persisted_variables ORDER BY 1;", mysqlQuery)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range ls {
		name, v, _ := strings.Cut(l, "\t")
		if !plainNumber.MatchString(v) {
			v = "'" + strings.NewReplacer(`\`, `\\`, "'", "''").Replace(v) + "'"
		}
		if _, err := to.lines(ctx, mysqlEnv(to.d), "SET PERSIST_ONLY "+backquoted(name)+" = "+v+";", mysqlQuery); err != nil {
			lost = append(lost, name)
			continue
		}
		kept = append(kept, name)
	}
	return kept, lost, nil
}

// ---- Postgres ----

const pgQuery = `exec psql -X -U "$PFY_U" -d "$PFY_D" -v ON_ERROR_STOP=1 -q -At -f -`

func pgEnv(d *spec.DB, db string) map[string]string {
	return map[string]string{"PFY_U": d.User, "PFY_D": db, "PGPASSWORD": d.Password, "PGOPTIONS": "-c client_min_messages=warning"}
}

// pgDatabases lists the databases of a server. template1 always accepts
// connections and is never copied.
func pgDatabases(ctx context.Context, s dbEnd) ([]string, error) {
	return s.lines(ctx, pgEnv(s.d, "template1"), `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY datname;`, pgQuery)
}

func copyPG(ctx context.Context, rep *ops.Reporter, from, to dbEnd) error {
	dbs, err := pgDatabases(ctx, from)
	if err != nil {
		return err
	}
	// Roles, their passwords and memberships. The admin exists on both
	// sides, so that one line fails and nothing else may.
	var log bytes.Buffer
	err = pipe(ctx, from, pgEnv(from.d, "template1"), `exec pg_dumpall -U "$PFY_U" -l template1 --globals-only --no-password`,
		to, pgEnv(to.d, "template1"), `psql -X -U "$PFY_U" -d "$PFY_D" -q -f - 2>&1`, &limitedBuffer{b: &log, max: 1 << 20})
	if err != nil {
		return fmt.Errorf("copy the roles: %w", err)
	}
	for _, l := range strings.Split(log.String(), "\n") {
		if strings.Contains(l, "ERROR:") && !(strings.Contains(l, "role ") && strings.Contains(l, "already exists")) {
			return fmt.Errorf("copy the roles: %s", strings.TrimSpace(l))
		}
	}
	rep.Logf("copied the roles")
	// The new server made some databases when it started: --create needs a
	// clean slate, and brings each database's own settings.
	made, err := pgDatabases(ctx, to)
	if err != nil {
		return err
	}
	for _, db := range made {
		if err := to.exec(ctx, pgEnv(to.d, db), nil, io.Discard, `exec dropdb -U "$PFY_U" --no-password --if-exists --maintenance-db=template1 "$PFY_D"`); err != nil {
			return fmt.Errorf("prepare %s: %w", db, err)
		}
	}
	for _, db := range dbs {
		var out bytes.Buffer
		if err := pipe(ctx, from, pgEnv(from.d, db), `exec pg_dump -U "$PFY_U" -d "$PFY_D" --create --format=custom --compress=1 --no-password`,
			to, pgEnv(to.d, "template1"), `exec pg_restore -U "$PFY_U" -d "$PFY_D" --create --exit-on-error --no-password`, &limitedBuffer{b: &out, max: 1 << 16}); err != nil {
			return fmt.Errorf("copy database %s: %w", db, err)
		}
		// Up to Postgres 14 everyone may create tables in the schema public;
		// a dump doesn't mention it, and newer servers don't allow it.
		open, err := from.lines(ctx, pgEnv(from.d, db), `SELECT 1 FROM pg_namespace WHERE nspname = 'public' AND has_schema_privilege('public', oid, 'CREATE');`, pgQuery)
		if err == nil && len(open) > 0 {
			_, err = to.lines(ctx, pgEnv(to.d, db), `GRANT CREATE ON SCHEMA public TO PUBLIC;`, pgQuery)
		}
		if err != nil {
			return fmt.Errorf("rights in database %s: %w", db, err)
		}
		rep.Logf("copied database %s", db)
	}
	return nil
}

// Everything but what extensions bring themselves, and what belongs to the
// server. Printed as "<what>\t<value>".
const pgInventorySQL = `
SET search_path = pg_catalog;
CREATE TEMP VIEW own AS
  SELECT c.oid, c.relkind, n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_(toast|temp)'
    AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e');
SELECT 'extension ' || extname || E'\tyes' FROM pg_extension;
SELECT CASE relkind WHEN 'p' THEN 'partitioned tables' WHEN 'v' THEN 'views' WHEN 'm' THEN 'materialized views' WHEN 'i' THEN 'indexes' WHEN 'I' THEN 'partitioned indexes'
         WHEN 'S' THEN 'sequences' WHEN 'c' THEN 'types' WHEN 'f' THEN 'foreign tables' ELSE 'relations ' || relkind::text END || E'\t' || count(*)
  FROM own LEFT JOIN pg_index i ON i.indexrelid = own.oid WHERE relkind NOT IN ('r', 't') AND i.indisvalid IS NOT false GROUP BY relkind;
SELECT E'functions\t' || count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_(toast|temp)'
    AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e');
SELECT E'triggers\t' || count(*) FROM pg_trigger t JOIN own ON own.oid = t.tgrelid WHERE NOT t.tgisinternal;
SELECT E'anyone may create in public\t' || has_schema_privilege('public', oid, 'CREATE') FROM pg_namespace WHERE nspname = 'public';
SELECT E'large objects\t' || count(*) FROM pg_largeobject_metadata;
SELECT format('SELECT %L || count(*) FROM %I.%I', 'table ' || nspname || '.' || relname || E'\t', nspname, relname)
  FROM own WHERE relkind = 'r' \gexec
SELECT format('SELECT %L || last_value || '' '' || is_called FROM %I.%I', 'sequence ' || nspname || '.' || relname || E'\t', nspname, relname)
  FROM own WHERE relkind = 'S' \gexec
`

func pgInventory(ctx context.Context, s dbEnd) (dbInventory, error) {
	inv := dbInventory{}
	roles, err := s.lines(ctx, pgEnv(s.d, "template1"), `SELECT rolname FROM pg_roles WHERE rolname !~ '^pg_';`, pgQuery)
	if err != nil {
		return nil, err
	}
	for _, r := range roles {
		inv["\trole "+r] = "yes"
	}
	dbs, err := pgDatabases(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, db := range dbs {
		// A read-only server refuses even a temporary view.
		env := pgEnv(s.d, db)
		env["PGOPTIONS"] += " -c default_transaction_read_only=off"
		ls, err := s.lines(ctx, env, pgInventorySQL, pgQuery)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", db, err)
		}
		inv.add(db, ls)
	}
	return inv, nil
}

func (a dbInventory) add(db string, lines []string) {
	a[db+"\tdatabase"] = "yes"
	for _, l := range lines {
		if i := strings.LastIndex(l, "\t"); i > 0 {
			a[db+"\t"+l[:i]] = l[i+1:]
		}
	}
}

// ---- MySQL and MariaDB ----

const (
	// A server's own sql_mode may change how quotes and backslashes read.
	mysqlClient = `"$(command -v mariadb || command -v mysql)" -uroot -h 127.0.0.1 --default-character-set=utf8mb4 --init-command="SET SESSION sql_mode=''"`
	mysqlQuery  = `exec ` + mysqlClient + ` -N -B -r`
	mysqlSystem = `('information_schema', 'mysql', 'performance_schema', 'sys')`
)

func mysqlEnv(d *spec.DB) map[string]string { return map[string]string{"MYSQL_PWD": d.Password} }

func mysqlDatabases(ctx context.Context, s dbEnd) ([]string, error) {
	return s.lines(ctx, mysqlEnv(s.d), `SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME NOT IN `+mysqlSystem+` ORDER BY 1;`, mysqlQuery)
}

// mysqlAccounts are the accounts people made: 'user'@'host', quoted, with
// how they log in. Those the image brings are left out.
func mysqlAccounts(ctx context.Context, s dbEnd) (accounts, plugins []string, err error) {
	ls, err := s.lines(ctx, mysqlEnv(s.d), `SELECT CONCAT(QUOTE(User), '@', QUOTE(Host), '\t', plugin) FROM mysql.user
WHERE Host <> '' AND User NOT IN ('mysql.sys', 'mysql.session', 'mysql.infoschema', 'mariadb.sys', 'healthcheck', 'root', '');`, mysqlQuery)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range ls {
		a, p, _ := strings.Cut(l, "\t")
		accounts, plugins = append(accounts, a), append(plugins, p)
	}
	return accounts, plugins, nil
}

// mysqlRoots are the accounts of root for other machines, quoted. The image
// makes one for all of them; its owner may have changed that.
func mysqlRoots(ctx context.Context, s dbEnd) ([]string, error) {
	return s.lines(ctx, mysqlEnv(s.d), `SELECT CONCAT(QUOTE(User), '@', QUOTE(Host)) FROM mysql.user WHERE User = 'root' AND Host NOT IN ('', 'localhost') ORDER BY 1;`, mysqlQuery)
}

// without is a without what b has too.
func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(v string) bool { return slices.Contains(b, v) })
}

// defaultRole is the part of CREATE USER that needs the roles to be granted
// already.
var defaultRole = regexp.MustCompile("(?i) DEFAULT ROLE ((?:`(?:[^`]|``)*`@`(?:[^`]|``)*`,?)+)")

// mariaRoles are MariaDB's roles, which aren't accounts there.
func mariaRoles(ctx context.Context, s dbEnd) ([]string, error) {
	if s.d.Engine != spec.EngineMariaDB {
		return nil, nil
	}
	return s.lines(ctx, mysqlEnv(s.d), `SELECT User FROM mysql.user WHERE is_role = 'Y' AND User <> 'PUBLIC' ORDER BY 1;`, mysqlQuery)
}

// dynamicPrivileges are the privileges a MySQL server knows by a name that
// plugins and releases add and remove.
func dynamicPrivileges(ctx context.Context, s dbEnd) (map[string]bool, error) {
	if s.d.Engine != spec.EngineMySQL {
		return nil, nil
	}
	ls, err := s.lines(ctx, mysqlEnv(s.d), "SHOW PRIVILEGES;", mysqlQuery)
	out := map[string]bool{}
	for _, l := range ls {
		name, _, _ := strings.Cut(l, "\t")
		out[strings.ToUpper(name)] = true
	}
	return out, err
}

var (
	dynamicPrivilege = regexp.MustCompile(`^[A-Z]+(_[A-Z]+)+$`)
	globalGrant      = regexp.MustCompile(`^GRANT ([A-Z_, ]+) ON \*\.\* TO (.*)$`)
)

// knownGrant leaves out of a GRANT what the new version has no name for
// any more, "" when nothing is left.
func knownGrant(l string, have map[string]bool) string {
	m := globalGrant.FindStringSubmatch(l)
	if m == nil || have == nil {
		return l
	}
	var ps []string
	for _, p := range strings.Split(m[1], ",") {
		p = strings.TrimSpace(p)
		if p == "SET_USER_ID" && !have[p] { // 8.4 split it in two
			ps = append(ps, "SET_ANY_DEFINER", "ALLOW_NONEXISTENT_DEFINER")
		} else if !dynamicPrivilege.MatchString(p) || have[p] {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 {
		return ""
	}
	return "GRANT " + strings.Join(ps, ", ") + " ON *.* TO " + m[2]
}

func copyMySQL(ctx context.Context, rep *ops.Reporter, from, to dbEnd) error {
	dbs, err := mysqlDatabases(ctx, from)
	if err != nil {
		return err
	}
	accounts, _, err := mysqlAccounts(ctx, from)
	if err != nil {
		return err
	}
	rootsWere, err := mysqlRoots(ctx, from)
	if err != nil {
		return err
	}
	rootsAre, err := mysqlRoots(ctx, to)
	if err != nil {
		return err
	}
	accounts = append(accounts, without(rootsWere, rootsAre)...)
	roles, err := mariaRoles(ctx, from)
	if err != nil {
		return err
	}
	have, err := dynamicPrivileges(ctx, to)
	if err != nil {
		return err
	}
	// Accounts come first (views and routines name their owner), what
	// they may do last. A server only shows password hashes it can print.
	hex := ""
	if from.d.Engine == spec.EngineMySQL {
		hex = "/*!80017 SET SESSION print_identified_with_as_hex = ON */;\n"
	}
	var make, grants, defaults strings.Builder
	extra, _, err := mysqlAccounts(ctx, to) // made when the new server started
	if err != nil {
		return err
	}
	for _, a := range extra {
		make.WriteString("DROP USER IF EXISTS " + a + ";\n")
	}
	rights := func(a string) error {
		ls, err := from.lines(ctx, mysqlEnv(from.d), "SHOW GRANTS FOR "+a+";", mysqlQuery)
		if err != nil {
			return fmt.Errorf("read the rights of %s: %w", a, err)
		}
		for _, l := range ls {
			if strings.HasPrefix(l, "SET DEFAULT ROLE") {
				defaults.WriteString(l + ";\n")
			} else if l = knownGrant(l, have); l != "" {
				grants.WriteString(l + ";\n")
			}
		}
		return nil
	}
	for _, r := range roles {
		make.WriteString("CREATE ROLE " + backquoted(r) + ";\n")
		if err := rights(backquoted(r)); err != nil {
			return err
		}
	}
	for _, a := range accounts {
		ls, err := from.lines(ctx, mysqlEnv(from.d), hex+"SHOW CREATE USER "+a+";", mysqlQuery)
		if err != nil {
			return fmt.Errorf("read account %s: %w", a, err)
		}
		create := strings.Join(ls, "\n")
		if m := defaultRole.FindStringSubmatch(create); m != nil {
			create = strings.Replace(create, m[0], "", 1)
			defaults.WriteString("ALTER USER " + a + m[0] + ";\n")
		}
		make.WriteString("DROP USER IF EXISTS " + a + ";\n" + create + ";\n")
		had := grants.Len()
		if err := rights(a); err != nil {
			return err
		}
		if slices.Contains(rootsWere, a) {
			// The rest of the copy may log in as this one.
			make.WriteString(grants.String()[had:])
		}
	}
	if make.Len() > 0 {
		if err := to.exec(ctx, mysqlEnv(to.d), strings.NewReader(make.String()), io.Discard, "exec "+mysqlClient); err != nil {
			return fmt.Errorf("copy the accounts: %w", unquoted(err))
		}
		rep.Logf("copied %d account(s)", len(accounts)+len(roles))
	}
	// Databases the new server made when it started, and only those.
	made, err := mysqlDatabases(ctx, to)
	if err != nil {
		return err
	}
	for _, db := range made {
		if err := to.exec(ctx, mysqlEnv(to.d), strings.NewReader("DROP DATABASE "+backquoted(db)+";"), io.Discard, "exec "+mysqlClient); err != nil {
			return fmt.Errorf("prepare %s: %w", db, err)
		}
	}
	// All in one go: the views come after every table, so they may read
	// other databases. One name per line in PFY_DBS.
	const dump = `bin="$(command -v mariadb-dump || command -v mysqldump)"
IFS='
'
set -f
set -- $PFY_DBS
set -- --databases "$@"
"$bin" --help 2>/dev/null | grep -q -- --set-gtid-purged && set -- --set-gtid-purged=OFF "$@"
[ -n "$PFY_HISTORY" ] && set -- --dump-history "$@"
exec "$bin" -uroot -h 127.0.0.1 --default-character-set=utf8mb4 --single-transaction --quick --routines --triggers --events --hex-blob --no-tablespaces "$@"`
	if len(dbs) > 0 {
		versioned, err := versionedTables(ctx, from)
		if err != nil {
			return err
		}
		env := mysqlEnv(from.d)
		env["PFY_DBS"] = strings.Join(dbs, "\n")
		if len(versioned) > 0 {
			env["PFY_HISTORY"] = "1"
		}
		if err := pipe(ctx, from, env, dump, to, mysqlEnv(to.d), "exec "+mysqlClient, io.Discard); err != nil {
			return fmt.Errorf("copy the databases: %w", unquoted(err))
		}
		rep.Logf("copied %s", strings.Join(dbs, ", "))
	}
	if grants.Len()+defaults.Len() > 0 {
		if err := to.exec(ctx, mysqlEnv(to.d), strings.NewReader(grants.String()+"FLUSH PRIVILEGES;\n"+defaults.String()), io.Discard, "exec "+mysqlClient); err != nil {
			return fmt.Errorf("copy the accounts' rights: %w", unquoted(err))
		}
	}
	// Last, and through the socket: one of them may be how Passify logs in.
	if drop := without(rootsAre, rootsWere); len(drop) > 0 {
		q := "DROP USER " + strings.Join(drop, ", ") + ";"
		err := to.exec(ctx, mysqlEnv(to.d), strings.NewReader(q), io.Discard, "exec "+strings.Replace(mysqlClient, "-h 127.0.0.1", "-h localhost", 1))
		if err != nil && strings.Contains(err.Error(), "ERROR 2002") {
			// No socket where the client looks for it: the usual way then.
			err = to.exec(ctx, mysqlEnv(to.d), strings.NewReader(q), io.Discard, "exec "+mysqlClient)
		}
		if err != nil {
			return fmt.Errorf("remove %s, which the original doesn't have: %w", strings.Join(drop, ", "), err)
		}
	}
	return nil
}

// versionedTables are MariaDB's tables that keep the history of their rows.
func versionedTables(ctx context.Context, s dbEnd) ([]string, error) {
	return s.lines(ctx, mysqlEnv(s.d), `SELECT CONCAT(TABLE_SCHEMA, '.', TABLE_NAME) FROM information_schema.TABLES WHERE TABLE_TYPE = 'SYSTEM VERSIONED' ORDER BY 1;`, mysqlQuery)
}

func backquoted(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

func mysqlInventory(ctx context.Context, s dbEnd) (dbInventory, error) {
	inv := dbInventory{}
	accounts, _, err := mysqlAccounts(ctx, s)
	if err != nil {
		return nil, err
	}
	roots, err := mysqlRoots(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, a := range append(accounts, roots...) {
		inv["\taccount "+a] = "yes"
	}
	roles, err := mariaRoles(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, r := range roles {
		inv["\trole "+r] = "yes"
	}
	dbs, err := mysqlDatabases(ctx, s)
	if err != nil {
		return nil, err
	}
	for _, db := range dbs {
		lit := sqlString(db)
		ls, err := s.lines(ctx, mysqlEnv(s.d), `SELECT CONCAT('views\t', COUNT(*)) FROM information_schema.VIEWS WHERE TABLE_SCHEMA = `+lit+`;
SELECT CONCAT('routines\t', COUNT(*)) FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = `+lit+`;
SELECT CONCAT('triggers\t', COUNT(*)) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = `+lit+`;
SELECT CONCAT('events\t', COUNT(*)) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = `+lit+`;
SELECT CONCAT('index columns\t', COUNT(*)) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = `+lit+`;`, mysqlQuery)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", db, err)
		}
		tables, err := s.lines(ctx, mysqlEnv(s.d), `SELECT CONCAT(IF(TABLE_TYPE = 'SYSTEM VERSIONED', 'h', '-'), TABLE_NAME) FROM information_schema.TABLES WHERE TABLE_SCHEMA = `+lit+` AND TABLE_TYPE <> 'VIEW' ORDER BY 1;`, mysqlQuery)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", db, err)
		}
		if len(tables) > 0 {
			var q strings.Builder
			for _, t := range tables {
				all := ""
				if t[0] == 'h' {
					all = " FOR SYSTEM_TIME ALL"
				}
				t = t[1:]
				fmt.Fprintf(&q, "SELECT CONCAT(%s, COUNT(*)) FROM %s.%s%s;\n", sqlString("table "+t+"\t"), backquoted(db), backquoted(t), all)
			}
			counts, err := s.lines(ctx, mysqlEnv(s.d), q.String(), mysqlQuery)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", db, err)
			}
			ls = append(ls, counts...)
		}
		inv.add(db, ls)
	}
	return inv, nil
}

// ---- what stays behind ----

// notCopied names what a server has that a copy leaves out, for people to
// set up again.
func notCopied(ctx context.Context, s dbEnd) (out []string, err error) {
	ask := func(what, q string) {
		if err != nil {
			return
		}
		var ls []string
		if s.d.Engine == spec.EnginePostgres {
			ls, err = s.lines(ctx, pgEnv(s.d, "template1"), q, pgQuery)
		} else {
			ls, err = s.lines(ctx, mysqlEnv(s.d), q, mysqlQuery)
		}
		if err == nil && len(ls) > 0 {
			out = append(out, what+" "+strings.Join(ls, ", "))
		}
	}
	switch s.d.Engine {
	case spec.EnginePostgres:
		ask("replication slot", `SELECT slot_name FROM pg_replication_slots ORDER BY 1;`)
		ask("running subscription (it is copied switched off)", `SELECT subname || ' of ' || datname FROM pg_subscription JOIN pg_database d ON d.oid = subdbid WHERE subenabled ORDER BY 1;`)
		ask("what was put into template1:", `SET search_path = pg_catalog;
SELECT 'extension ' || extname FROM pg_extension WHERE extname <> 'plpgsql' UNION ALL
SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_(toast|temp)' AND c.relkind NOT IN ('i', 'I')
  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e') UNION ALL
SELECT p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_(toast|temp)'
  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e');`)
	case spec.EngineMySQL, spec.EngineMariaDB:
		ask("remote server (CREATE SERVER)", `SELECT Server_name FROM mysql.servers ORDER BY 1;`)
		ask("installed plugin", `SELECT name FROM mysql.plugin ORDER BY 1;`)
		ask("loadable function", `SELECT name FROM mysql.func ORDER BY 1;`)
		if s.d.Engine == spec.EngineMySQL {
			if have, herr := s.lines(ctx, mysqlEnv(s.d), `SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'mysql' AND TABLE_NAME = 'component';`, mysqlQuery); herr != nil || len(have) > 0 {
				ask("installed component", `SELECT component_urn FROM mysql.component ORDER BY 1;`)
			}
		}
	}
	return out, err
}

// ---- what the other side must have ----

// missingInTarget says what a copy would miss in the new server, before
// anything stops: extensions, ways to log in.
func missingInTarget(ctx context.Context, from, to dbEnd) error {
	switch from.d.Engine {
	case spec.EnginePostgres:
		return pgMissing(ctx, from, to)
	case spec.EngineMySQL, spec.EngineMariaDB:
		return mysqlMissing(ctx, from, to)
	}
	return nil
}

func pgMissing(ctx context.Context, from, to dbEnd) error {
	spaces, err := from.lines(ctx, pgEnv(from.d, "template1"), `SELECT spcname FROM pg_tablespace WHERE spcname NOT IN ('pg_default', 'pg_global');`, pgQuery)
	if err != nil {
		return err
	}
	if len(spaces) > 0 {
		return fmt.Errorf("it keeps data outside its own folder (tablespace %s), which can't be copied", strings.Join(spaces, ", "))
	}
	closed, err := from.lines(ctx, pgEnv(from.d, "template1"), `SELECT datname FROM pg_database WHERE (NOT datallowconn OR datistemplate) AND datname NOT IN ('template0', 'template1');`, pgQuery)
	if err != nil {
		return err
	}
	if len(closed) > 0 {
		return fmt.Errorf("template databases and those that take no connections can't be copied; drop or open them first: %s", strings.Join(closed, ", "))
	}
	ls, err := to.lines(ctx, pgEnv(to.d, "template1"), `SELECT name FROM pg_available_extensions;`, pgQuery)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, l := range ls {
		have[l] = true
	}
	dbs, err := pgDatabases(ctx, from)
	if err != nil {
		return err
	}
	missing := map[string]bool{}
	for _, db := range dbs {
		exts, err := from.lines(ctx, pgEnv(from.d, db), `SELECT extname FROM pg_extension;`, pgQuery)
		if err != nil {
			return fmt.Errorf("%s: %w", db, err)
		}
		for _, x := range exts {
			if !have[x] {
				missing[x] = true
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s doesn't have the extension(s) %s, which the database uses: choose an image that brings them", to.d.Image(), strings.Join(slices.Sorted(maps.Keys(missing)), ", "))
	}
	return nil
}

func mysqlMissing(ctx context.Context, from, to dbEnd) error {
	accounts, plugins, err := mysqlAccounts(ctx, from)
	if err != nil {
		return err
	}
	ls, err := to.lines(ctx, mysqlEnv(to.d), `SELECT PLUGIN_NAME FROM information_schema.PLUGINS WHERE PLUGIN_STATUS = 'ACTIVE' AND PLUGIN_TYPE = 'AUTHENTICATION';`, mysqlQuery)
	if err != nil {
		return err
	}
	versioned, err := versionedTables(ctx, from)
	if err != nil {
		return err
	}
	if len(versioned) > 0 {
		if err := from.exec(ctx, nil, nil, io.Discard, `"$(command -v mariadb-dump || command -v mysqldump)" --help | grep -q -- --dump-history`); err != nil {
			return fmt.Errorf("the history of these tables can't be copied by this version; upgrade within %s to a newer release first: %s", from.d.Image(), strings.Join(versioned, ", "))
		}
	}
	var bad []string
	for i, a := range accounts {
		if plugins[i] != "" && !slices.Contains(ls, plugins[i]) {
			bad = append(bad, a+" ("+plugins[i]+")")
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		return fmt.Errorf("these accounts log in a way %s no longer supports; change them first (ALTER USER … IDENTIFIED WITH caching_sha2_password BY …): %s", to.d.Image(), strings.Join(bad, ", "))
	}
	return nil
}

// unquoted drops the rest of a MySQL syntax error, which quotes the
// statement: it can hold a password hash or data.
func unquoted(err error) error {
	if msg, _, quotes := strings.Cut(err.Error(), " near "); quotes {
		return errors.New(msg)
	}
	return err
}
