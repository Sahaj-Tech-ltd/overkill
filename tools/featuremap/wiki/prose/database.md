## What this subsystem is

Overkill's database-backed stores (sessions, cron, goals, gateway state, memory, correction learning and more) run on PostgreSQL through the lib pq driver. Many other stores are plain files under the Overkill home, among them the journal, tags, playbooks, plans and standing orders ([[file:cmd/overkill/runtime_setup.go#L90-L112]], [[file:cmd/overkill/runtime_setup.go#L310-L313]]). This page covers how a command finds or starts that database, how the shared tables are migrated, and how the desktop app gives automation features a database of their own. The pieces are:

- `internal/runtimedb`: resolves the configuration and owns the pool, plus an optional private PostgreSQL process;
- `internal/localdb`: starts and stops a private PostgreSQL cluster from binaries already on disk;
- `internal/db` and `internal/dbschema`: the shared pool settings and the central migrations;
- `internal/testpg`: per-test schemas for integration tests;
- [[file:desktop/src/database.cjs]]: the desktop's Docker PostgreSQL for automation;
- [[file:cmd/overkill/database_runtime.go]]: the command-line glue.

See [[feature:managed-local-database]] and [[feature:database-migration-safety]].

## How a command opens its database

1. **Flags.** At init, [[go:cmd/overkill.addLocalDatabaseFlags]] adds three flags (local-database, local-database-bin, local-database-dir) to run, tui, serve and daemon start ([[file:cmd/overkill/database_runtime.go#L12-L16]], [[file:cmd/overkill/database_runtime.go#L50-L54]]). The tools-mcp command adds them too ([[file:cmd/overkill/tools_mcp_cmd.go#L138]]).
2. **Options.** [[go:cmd/overkill.commandDatabaseOptions]] builds a [[go:internal/runtimedb.Options]]. The URL comes from the DATABASE_URL variable first, then [[cfg:database_url]]. The managed cluster comes from [[cfg:local_database.enabled]], [[cfg:local_database.bin_dir]] and [[cfg:local_database.data_dir]]. Flags override all three when given ([[file:cmd/overkill/database_runtime.go#L18-L40]]).
3. **Open.** [[go:cmd/overkill.openCommandDatabase]] passes the options to [[go:internal/runtimedb.Open]] ([[file:internal/runtimedb/database.go#L37-L95]]):
   - an explicit URL always wins over a managed cluster;
   - with no URL and managed mode on, it needs a binary folder ("no binaries are downloaded"), defaults the data folder to a postgres folder in the Overkill home, creates a [[go:internal/localdb.Manager]] and starts it. A goroutine watches [[go:internal/localdb.Manager.Wait]] and cancels the owner's context if the database dies;
   - with no connection at all, it fails only when the caller passed required, and otherwise returns an owner with no pool;
   - otherwise it connects with [[go:internal/db.OpenContext]] under a 10-second deadline and runs [[go:internal/db.Migrate]].
4. **Close.** [[go:internal/runtimedb.Owner.Close]] closes the pool before stopping PostgreSQL, with a 12-second shutdown budget ([[file:internal/runtimedb/database.go#L97-L117]]).

Which commands require a database differs: serve, tui and the daemon pass required, and so does the cron store opener. Run, audit, procedures and tools-mcp do not ([[file:cmd/overkill/serve_cmd.go#L44]], [[file:cmd/overkill/tui.go#L53]], [[file:cmd/overkill/daemon.go#L140]], [[file:cmd/overkill/cron_cmd.go#L170]], [[file:cmd/overkill/run.go#L152]]). [[go:internal/config.Config.Warnings]] warns when no URL is set and the local cluster is off ([[file:internal/config/validate.go#L194-L196]]).

## Pool and migrations

[[go:internal/db.OpenContext]] pings within the caller's deadline, then caps the pool at 25 open and 5 idle connections with 30-minute lifetimes ([[file:internal/db/db.go#L29-L43]]). [[go:internal/db.Migrate]] defines only two tables itself, agent flows and memory entries. Its comments point every other table at the store that owns it ([[file:internal/db/db.go#L48-L113]]).

Migrate hands its two tables to [[go:internal/dbschema.Bootstrap]], which applies six migration groups in one transaction: suspensions, automation routines, goals, gateway bookmarks, gateway input history and those two tables ([[file:internal/dbschema/schema.go#L49-L56]]). The shared helper [[go:internal/dbschema.apply]] first takes a transaction-scoped advisory lock for each group, keyed on the current schema plus the group name, and only then runs the statements ([[file:internal/dbschema/schema.go#L17-L44]]). Store constructors call single-group entry points such as [[go:internal/dbschema.Goals]] and [[go:internal/dbschema.Suspensions]], which take the same lock keys as Bootstrap. A bootstrap and a store that start together therefore wait for each other instead of racing. [[go:internal/dbschema.FlowStates]] uses the same helper for the daemon's flow-state table, under its own key. The statements are additive: ALTER TABLE ... ADD COLUMN IF NOT EXISTS keeps rows written by older schemas ([[file:internal/dbschema/schema.go#L66-L94]], [[file:internal/dbschema/goal.go#L13-L41]]).

## The private cluster (localdb)

[[go:internal/localdb.NewManager]] accepts only absolute paths. It checks that postgres, initdb and pg_ctl exist and refuses a data folder that is a symlink ([[file:internal/localdb/manager.go#L113-L175]]). [[go:internal/localdb.Manager.Start]] ([[file:internal/localdb/lifecycle.go#L24-L101]]):

1. takes an exclusive file lock next to the data folder, so only one process owns the cluster ([[go:internal/localdb.Manager.acquire]]);
2. reads the major version from postgres --version;
3. loads or creates the ownership metadata through [[go:internal/localdb.Manager.loadOrInitialize]]. On first use this means a random 64-hex password and cluster id, and initdb into a staging folder with SCRAM auth, which is then renamed into place. Any mismatch fails and keeps the data: an unknown non-empty folder, corrupt metadata, a different major version or a wrong cluster marker ([[file:internal/localdb/manager.go#L240-L342]]);
4. stops a leftover server with [[go:internal/localdb.Manager.recoverOrphan]], but only when its PID, start time and port match the metadata and it accepts the stored password ([[file:internal/localdb/lifecycle.go#L259-L294]]);
5. reserves a free loopback port, starts postgres bound to 127.0.0.1 with 32 MB of shared buffers, waits until it is ready and creates the overkill database. It tries up to three ports, moving on only when PostgreSQL reports that it could not bind its socket.

[[go:internal/localdb.ConnectionInfo]] keeps the password unexported and redacts it from String ([[file:internal/localdb/manager.go#L38-L56]]).

## Desktop: two databases

**Backend.** The desktop backend runs the hidden [[cli:overkill desktop-server]] with a bundled native PostgreSQL and a postgres folder in the home ([[file:desktop/src/backend.cjs#L79]]). [[go:cmd/overkill.runDesktopServer]] drives [[go:internal/localdb.Manager]] directly rather than through runtimedb, then migrates and opens the session store ([[file:cmd/overkill/desktop_cmd.go#L62-L127]]).

**Automation.** Cron, the daemon and the other automation features get a second database: a Docker container managed by [[js:desktop/src/database.cjs#LocalDatabase]] ([[file:desktop/src/database.cjs#L1-L6]]).
- [[js:desktop/src/database.cjs#LocalDatabase.start]] runs the postgres:16 image with pull disabled, a loopback-only port, a random password and a fresh volume. It then polls pg_isready and a select 1 for up to 90 seconds.
- The password is sealed with Electron safeStorage when it is available ([[js:desktop/src/database.cjs#LocalDatabase.seal]]).
- [[js:desktop/src/database.cjs#LocalDatabase.useExternal]] stores a user-supplied postgres URL instead.
- [[js:desktop/src/database.cjs#LocalDatabase.apply]] sets or clears DATABASE_URL in the environment Overkill's own child processes get.
- [[js:desktop/src/database.cjs#LocalDatabase.pull]] downloads the image, only on a click.

The main process registers [[ipc:desktop:db:state]], [[ipc:desktop:db:start]], [[ipc:desktop:db:stop]], [[ipc:desktop:db:pull]], [[ipc:desktop:db:useExternal]] and [[ipc:desktop:db:forget]]. It closes the tool-server pool whenever the URL changes, and stops the daemon before stopping the database ([[file:desktop/src/main.cjs#L360-L372]]). The renderer reaches them through preload APIs such as [[preload:overkill.database.forget]]. The Setup tab of the automation panel shows the state and offers download, set up, start, stop, "use your own PostgreSQL" and forget ([[file:desktop/src/team.js#L3323-L3337]]).

## Tests

[[go:internal/testpg.Open]] reads PG_TEST_URL or DATABASE_URL. It skips the test when neither is set, or fails it when OVERKILL_REQUIRE_TEST_DB is 1. Otherwise it creates a random schema and points search_path at it on every connection, then drops the schema on cleanup ([[file:internal/testpg/testpg.go#L23-L115]]). The graph lists it as dead code only because the extractor skips test files.

## Known gaps

- **Not every store uses the locked migration path.** Some stores still run a plain CREATE TABLE IF NOT EXISTS with no advisory lock, for example the automation alarm store ([[file:internal/automation/alarm_store.go#L77-L82]]). This is why [[feature:database-migration-safety]] is claim-partial.
- **Two desktop databases.** The desktop backend and the desktop's automation features use different PostgreSQL servers: the bundled native cluster and the Docker container. Data written by one is not visible to the other.
- **The class shows as dead code.** [[js:desktop/src/database.cjs#LocalDatabase]] is listed as a dead-code candidate only because jsextract does not link the class to its constructor call in main.cjs ([[file:desktop/src/main.cjs#L41]], [[file:desktop/src/main.cjs#L360]]).
- **Tests require an external server.** Integration tests need a PostgreSQL you set up yourself. Nothing in testpg starts one through localdb.
