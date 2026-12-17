// Package store persists priced records durably so reports are fast and data
// survives Claude Code's automatic session cleanup.
//
// The implementation uses modernc.org/sqlite (pure-Go, no CGO) in WAL mode, so a
// running `watch` and an ad-hoc `report` can touch the DB concurrently on every
// OS without a C toolchain.
package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/nlink-jp/claude-usage-lens/core/model"
)

// Store is the persistence boundary. Implementations must be safe to Open from a
// scheduled `ingest` and a long-running `watch` alike.
type Store interface {
	// Upsert idempotently inserts records keyed by MessageID (the global dedup
	// key). It MUST NOT delete existing rows — that is what makes stored data
	// outlive deletion of the source transcripts. Returns the count newly inserted.
	Upsert(recs []model.PricedRecord) (inserted int, err error)

	// Query returns priced records matching the filter, ordered by timestamp.
	Query(f Filter) ([]model.PricedRecord, error)

	// RepriceCode recomputes cost_usd for every stored `code` record using price,
	// from the token columns already in the store — no source transcript needed.
	// This is what makes a pricing-table change (a newly released model, a rate
	// revision) apply to history, instead of only to records ingested afterwards:
	// ingest is incremental, so already-read bytes are never re-priced.
	//
	// `cowork` rows are deliberately untouched — their cost is Anthropic's own
	// audited total_cost_usd, not something we compute. dryRun reports what would
	// change without writing.
	RepriceCode(price func(model.UsageRecord) model.Cost, dryRun bool) (RepriceResult, error)

	// IngestState / SetIngestState track how far each source file has been read,
	// so ingest only consumes bytes appended since last time.
	IngestState(path string) (offset int64, ok bool, err error)
	SetIngestState(path string, size, mtime, offset int64) error

	// RecordIngestRun notes that an ingest of every source finished now, having
	// skipped fileErrors unreadable files. It is written even when nothing was
	// new: that is what tells "nothing was used" from "nothing was ingested".
	RecordIngestRun(fileErrors int) error

	// BeginIngest goes before anything an ingest stores. Every write from then on
	// is marked as this build's and is no sign that the store is current; only
	// RecordIngestRun says that. What an older build ingested, which leaves no
	// other trace, is taken over first.
	BeginIngest() error

	// UpsertLimitEvents idempotently inserts rate-limit events keyed by the
	// transcript record uuid. Returns the count newly inserted.
	UpsertLimitEvents(evs []model.LimitEvent) (inserted int, err error)

	// LimitEvents returns events in [since, until] (unix seconds; 0 = unbounded),
	// ordered by timestamp.
	LimitEvents(since, until int64) ([]model.LimitEvent, error)

	// AddCalibration persists a calibration point (ADR-0001) and returns its id.
	AddCalibration(c model.Calibration) (int64, error)

	// Calibrations returns all calibration points for a window (or all windows
	// when window is ""), newest ObservedAt first.
	Calibrations(window string) ([]model.Calibration, error)

	// DeleteCalibration removes one point; ok reports whether it existed.
	DeleteCalibration(id int64) (ok bool, err error)

	Close() error
}

// RepriceResult summarizes a RepriceCode pass. The USD totals cover the scanned
// (`code`) rows only, so OldTotalUSD → NewTotalUSD is the exact effect on the
// code-side cost; cowork totals are unaffected.
type RepriceResult struct {
	Scanned     int     // code rows examined
	Changed     int     // rows whose cost differed (written unless dryRun)
	OldTotalUSD float64 // sum of cost_usd before
	NewTotalUSD float64 // sum of cost_usd after
}

// Filter constrains a Query. Zero values mean "unbounded".
type Filter struct {
	Since  int64        // unix seconds; 0 = no lower bound
	Until  int64        // unix seconds; 0 = no upper bound
	Source model.Source // "" = all sources
}

const schema = `
CREATE TABLE IF NOT EXISTS usage_records (
  message_id    TEXT PRIMARY KEY,
  request_id    TEXT,
  ts            INTEGER,
  source        TEXT,
  entrypoint    TEXT,
  host          TEXT,
  session_id    TEXT,
  project       TEXT,
  model         TEXT,
  service_tier  TEXT,
  speed         TEXT,
  input_tokens  INTEGER,
  output_tokens INTEGER,
  cache_read    INTEGER,
  cache_1h      INTEGER,
  cache_5m      INTEGER,
  web_search    INTEGER,
  web_fetch     INTEGER,
  cost_usd      REAL,
  ingested_at   INTEGER
);
CREATE INDEX IF NOT EXISTS idx_usage_ts     ON usage_records(ts);
CREATE INDEX IF NOT EXISTS idx_usage_source ON usage_records(source);
CREATE INDEX IF NOT EXISTS idx_usage_model  ON usage_records(model);

CREATE TABLE IF NOT EXISTS ingest_state (
  path        TEXT PRIMARY KEY,
  size        INTEGER,
  mtime       INTEGER,
  last_offset INTEGER,
  updated_at  INTEGER
);

-- One row. finished_at and file_errors: the last ingest that read every source
-- and finished, or what BeginIngest took over; 0 when there is none. stored_at:
-- when a build that keeps this table last stored anything.
CREATE TABLE IF NOT EXISTS ingest_runs (
  id          INTEGER PRIMARY KEY CHECK (id = 1),
  finished_at INTEGER NOT NULL,
  file_errors INTEGER NOT NULL,
  stored_at   INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS limit_events (
  uuid             TEXT PRIMARY KEY,
  ts               INTEGER,
  source           TEXT,
  session_id       TEXT,
  status           INTEGER,
  message          TEXT,
  rate_limits_json TEXT,
  ingested_at      INTEGER
);
CREATE INDEX IF NOT EXISTS idx_limit_events_ts ON limit_events(ts);

CREATE TABLE IF NOT EXISTS calibrations (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at  INTEGER,
  observed_at INTEGER,
  resets_at   INTEGER,
  window      TEXT,
  utilization REAL,
  source      TEXT,
  note        TEXT
);
`

type sqliteStore struct {
	db *sql.DB
}

// Store file permissions. The DB holds metadata (project paths, timestamps) that
// is personal, so it's kept owner-only: the data dir is 0700 (which also shields
// the WAL/SHM sidecars) and the DB file is 0600.
//
// These are UNIX modes and only take effect on macOS/Linux. On Windows, Go's
// os.Chmod only toggles the read-only bit, so this does not owner-restrict the
// file; protection there relies on the user-profile ACLs (%LocalAppData%).
// Applying NTFS ACLs directly is out of scope (Windows is experimental anyway).
const (
	dirPerms    os.FileMode = 0o700
	dbFilePerms os.FileMode = 0o600
)

// Open opens (creating if absent) the SQLite store at path, enabling WAL mode
// and creating the schema.
func Open(path string) (Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, dirPerms); err != nil {
			return nil, err
		}
		// Tighten an already-existing data dir too (MkdirAll leaves its perms
		// untouched) so the WAL/SHM sidecars aren't exposed. Best-effort.
		_ = os.Chmod(dir, dirPerms)
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	for _, pragma := range []string{
		"PRAGMA busy_timeout=5000", // first: the next one already needs a lock
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	// Tighten the DB file to owner-only (SQLite creates it under the umask).
	// Best-effort and only for a real on-disk file (skips ":memory:").
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		_ = os.Chmod(path, dbFilePerms)
	}
	return &sqliteStore{db: db}, nil
}

// dsn names the store file to the driver. The driver takes a connection string,
// so a bare path with "?" in it would be cut there and the store created
// somewhere else.
func dsn(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return fileURI(filepath.ToSlash(path))
}

// fileURI is the file: URI of an absolute, slash-separated path, escaped. A
// Windows path ("C:/…") gets the leading slash that keeps its drive out of the
// URI's authority.
func fileURI(slashed string) string {
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

// addedColumns are columns introduced after the first release. `CREATE TABLE IF
// NOT EXISTS` leaves an existing table untouched, so a store created by an older
// build would otherwise keep the old shape and every write naming a new column
// would fail. Each entry is added only when absent, so migrate is idempotent and
// safe to run on every Open.
//
// Existing rows get the zero value, which for `speed` reads as standard — the
// truth for every record written before fast mode was modeled, since the speed
// was simply not recorded. Re-ingesting cannot recover it either: ingest is
// incremental and those bytes are already consumed.
var addedColumns = []struct{ name, decl string }{
	{"speed", "TEXT"},
}

// queryer is the read side a *sql.DB and a *sql.Tx share.
type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// columnsOf returns the column names of a table, none when it does not exist.
// table is one of this package's own names, never input.
func columnsOf(db queryer, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := map[string]bool{}
	for rows.Next() {
		var (
			cid         int
			name, ctype string
			notNull, pk int
			dflt        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		existing[name] = true
	}
	return existing, rows.Err()
}

func migrate(db *sql.DB) error {
	existing, err := columnsOf(db, "usage_records")
	if err != nil {
		return err
	}
	for _, c := range addedColumns {
		if existing[c.name] {
			continue
		}
		if _, err := db.Exec("ALTER TABLE usage_records ADD COLUMN " + c.name + " " + c.decl); err != nil {
			return fmt.Errorf("add column %s: %w", c.name, err)
		}
	}
	return nil
}

const upsertSQL = `INSERT INTO usage_records
 (message_id, request_id, ts, source, entrypoint, host, session_id, project, model, service_tier, speed,
  input_tokens, output_tokens, cache_read, cache_1h, cache_5m, web_search, web_fetch, cost_usd, ingested_at)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(message_id) DO NOTHING`

func (s *sqliteStore) Upsert(recs []model.PricedRecord) (int, error) {
	if len(recs) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(upsertSQL)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	defer stmt.Close()

	now := time.Now().Unix()
	inserted := 0
	for _, r := range recs {
		key := r.MessageID
		if key == "" {
			// Anomalous record with no message id — synthesize a stable key so we
			// neither drop it nor collide distinct records onto one row.
			key = "noid:" + r.RequestID + ":" + r.SessionID
		}
		var tsUnix int64
		if !r.Timestamp.IsZero() {
			tsUnix = r.Timestamp.Unix()
		}
		res, err := stmt.Exec(
			key, r.RequestID, tsUnix, string(r.Source), string(r.Entrypoint), r.Host,
			r.SessionID, r.Project, r.Model, r.ServiceTier, r.Speed,
			r.Usage.InputTokens, r.Usage.OutputTokens, r.Usage.CacheReadInputTokens,
			r.Usage.CacheCreation1h, r.Usage.CacheCreation5m,
			r.Usage.WebSearchRequests, r.Usage.WebFetchRequests, r.Cost.ListPriceUSD, now,
		)
		if err != nil {
			tx.Rollback()
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	if _, err := tx.Exec(markStored, now); err != nil {
		tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	return inserted, nil
}

const querySelect = `SELECT message_id, request_id, ts, source, entrypoint, host, session_id, project, model, service_tier,
 COALESCE(speed, ''), input_tokens, output_tokens, cache_read, cache_1h, cache_5m, web_search, web_fetch, cost_usd
 FROM usage_records WHERE 1=1`

func (s *sqliteStore) Query(f Filter) ([]model.PricedRecord, error) {
	return queryRecords(s.db, f)
}

func queryRecords(db queryer, f Filter) ([]model.PricedRecord, error) {
	q := querySelect
	var args []any
	if f.Since > 0 {
		q += " AND ts >= ?"
		args = append(args, f.Since)
	}
	if f.Until > 0 {
		q += " AND ts <= ?"
		args = append(args, f.Until)
	}
	if f.Source != "" {
		q += " AND source = ?"
		args = append(args, string(f.Source))
	}
	q += " ORDER BY ts"

	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.PricedRecord
	for rows.Next() {
		var r model.PricedRecord
		var tsUnix int64
		var src, ep string
		if err := rows.Scan(
			&r.MessageID, &r.RequestID, &tsUnix, &src, &ep, &r.Host,
			&r.SessionID, &r.Project, &r.Model, &r.ServiceTier, &r.Speed,
			&r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CacheReadInputTokens,
			&r.Usage.CacheCreation1h, &r.Usage.CacheCreation5m,
			&r.Usage.WebSearchRequests, &r.Usage.WebFetchRequests, &r.Cost.ListPriceUSD,
		); err != nil {
			return out, err
		}
		r.Source = model.Source(src)
		r.Entrypoint = model.Entrypoint(ep)
		r.Cost.Tier = r.ServiceTier
		if tsUnix > 0 {
			r.Timestamp = time.Unix(tsUnix, 0).UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// repriceSelect pulls exactly what Compute needs plus the current cost, for
// `code` rows only. Cowork costs are authoritative and never recomputed.
const repriceSelect = `SELECT message_id, model, service_tier, COALESCE(speed, ''),
 input_tokens, output_tokens, cache_read, cache_1h, cache_5m, web_search, web_fetch, cost_usd
 FROM usage_records WHERE source = 'code'`

func (s *sqliteStore) RepriceCode(price func(model.UsageRecord) model.Cost, dryRun bool) (RepriceResult, error) {
	var res RepriceResult

	// Collect first, then write: SQLite dislikes UPDATEs issued while its own
	// SELECT cursor is still open on the same table.
	type change struct {
		messageID string
		cost      float64
	}
	var changes []change

	rows, err := s.db.Query(repriceSelect)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var rec model.UsageRecord
		var old float64
		if err := rows.Scan(
			&rec.MessageID, &rec.Model, &rec.ServiceTier, &rec.Speed,
			&rec.Usage.InputTokens, &rec.Usage.OutputTokens, &rec.Usage.CacheReadInputTokens,
			&rec.Usage.CacheCreation1h, &rec.Usage.CacheCreation5m,
			&rec.Usage.WebSearchRequests, &rec.Usage.WebFetchRequests, &old,
		); err != nil {
			rows.Close()
			return res, err
		}
		rec.Source = model.SourceCode
		now := price(rec).ListPriceUSD

		res.Scanned++
		res.OldTotalUSD += old
		res.NewTotalUSD += now
		if now != old {
			res.Changed++
			changes = append(changes, change{rec.MessageID, now})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	if dryRun || len(changes) == 0 {
		return res, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return res, err
	}
	stmt, err := tx.Prepare("UPDATE usage_records SET cost_usd = ? WHERE message_id = ?")
	if err != nil {
		tx.Rollback()
		return res, err
	}
	defer stmt.Close()
	for _, c := range changes {
		if _, err := stmt.Exec(c.cost, c.messageID); err != nil {
			tx.Rollback()
			return res, err
		}
	}
	return res, tx.Commit()
}

func (s *sqliteStore) IngestState(path string) (int64, bool, error) {
	var off int64
	err := s.db.QueryRow("SELECT last_offset FROM ingest_state WHERE path = ?", path).Scan(&off)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return off, true, nil
}

func (s *sqliteStore) SetIngestState(path string, size, mtime, offset int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.Exec(markStored, now); err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO ingest_state (path, size, mtime, last_offset, updated_at)
		 VALUES (?,?,?,?,?)
		 ON CONFLICT(path) DO UPDATE SET
		   size=excluded.size, mtime=excluded.mtime,
		   last_offset=excluded.last_offset, updated_at=excluded.updated_at`,
		path, size, mtime, offset, now,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *sqliteStore) RecordIngestRun(fileErrors int) error {
	_, err := s.db.Exec(
		`INSERT INTO ingest_runs (id, finished_at, file_errors) VALUES (1,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   finished_at=excluded.finished_at, file_errors=excluded.file_errors`,
		time.Now().Unix(), fileErrors,
	)
	return err
}

// markStored goes into the transaction of every write whose time queryFreshness
// would otherwise take for an ingest at work. An ingest that is killed, fails or
// runs beside another one is therefore marked as far as it got.
const markStored = `INSERT INTO ingest_runs (id, finished_at, file_errors, stored_at) VALUES (1,0,0,?)
	 ON CONFLICT(id) DO UPDATE SET stored_at=max(stored_at, excluded.stored_at)`

func (s *sqliteStore) BeginIngest() error {
	f, err := queryFreshness(s.db)
	if err != nil || f.LastIngest.IsZero() {
		return err
	}
	// A complete run may have ended meanwhile; the later of the two stands.
	_, err = s.db.Exec(
		`INSERT INTO ingest_runs (id, finished_at, file_errors) VALUES (1,?,?)
		 ON CONFLICT(id) DO UPDATE SET finished_at=excluded.finished_at, file_errors=excluded.file_errors
		 WHERE excluded.finished_at > finished_at`,
		f.LastIngest.Unix(), f.FileErrors,
	)
	return err
}

func (s *sqliteStore) UpsertLimitEvents(evs []model.LimitEvent) (int, error) {
	if len(evs) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(`INSERT INTO limit_events
	 (uuid, ts, source, session_id, status, message, rate_limits_json, ingested_at)
	 VALUES (?,?,?,?,?,?,?,?)
	 ON CONFLICT(uuid) DO NOTHING`)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	defer stmt.Close()

	now := time.Now().Unix()
	inserted := 0
	for _, e := range evs {
		key := e.UUID
		if key == "" {
			// A uuid-less record cannot recur identically; key it by content so
			// re-ingest after an offset reset stays idempotent.
			key = fmt.Sprintf("nouuid:%s:%d:%d", e.SessionID, e.Timestamp.Unix(), e.Status)
		}
		var tsUnix int64
		if !e.Timestamp.IsZero() {
			tsUnix = e.Timestamp.Unix()
		}
		res, err := stmt.Exec(key, tsUnix, string(e.Source), e.SessionID, e.Status, e.Message, e.RateLimitsJSON, now)
		if err != nil {
			tx.Rollback()
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	return inserted, nil
}

func (s *sqliteStore) LimitEvents(since, until int64) ([]model.LimitEvent, error) {
	return queryLimitEvents(s.db, since, until)
}

func queryLimitEvents(db queryer, since, until int64) ([]model.LimitEvent, error) {
	q := `SELECT uuid, ts, source, session_id, status, message, rate_limits_json
	 FROM limit_events WHERE 1=1`
	var args []any
	if since > 0 {
		q += " AND ts >= ?"
		args = append(args, since)
	}
	if until > 0 {
		q += " AND ts <= ?"
		args = append(args, until)
	}
	q += " ORDER BY ts"

	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.LimitEvent
	for rows.Next() {
		var e model.LimitEvent
		var tsUnix int64
		var src string
		if err := rows.Scan(&e.UUID, &tsUnix, &src, &e.SessionID, &e.Status, &e.Message, &e.RateLimitsJSON); err != nil {
			return out, err
		}
		e.Source = model.Source(src)
		if tsUnix > 0 {
			e.Timestamp = time.Unix(tsUnix, 0).UTC()
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *sqliteStore) AddCalibration(c model.Calibration) (int64, error) {
	res, err := s.db.Exec(
		`INSERT INTO calibrations (created_at, observed_at, resets_at, window, utilization, source, note)
		 VALUES (?,?,?,?,?,?,?)`,
		time.Now().Unix(), c.ObservedAt.Unix(), c.ResetsAt.Unix(), c.Window, c.Utilization, c.Source, c.Note,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *sqliteStore) Calibrations(window string) ([]model.Calibration, error) {
	return queryCalibrations(s.db, window)
}

func queryCalibrations(db queryer, window string) ([]model.Calibration, error) {
	q := `SELECT id, created_at, observed_at, resets_at, window, utilization, source, note FROM calibrations`
	var args []any
	if window != "" {
		q += " WHERE window = ?"
		args = append(args, window)
	}
	q += " ORDER BY observed_at DESC, id DESC"

	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Calibration
	for rows.Next() {
		var c model.Calibration
		var created, observed, resets int64
		if err := rows.Scan(&c.ID, &created, &observed, &resets, &c.Window, &c.Utilization, &c.Source, &c.Note); err != nil {
			return out, err
		}
		c.CreatedAt = time.Unix(created, 0).UTC()
		c.ObservedAt = time.Unix(observed, 0).UTC()
		c.ResetsAt = time.Unix(resets, 0).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *sqliteStore) DeleteCalibration(id int64) (bool, error) {
	res, err := s.db.Exec("DELETE FROM calibrations WHERE id = ?", id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *sqliteStore) Close() error { return s.db.Close() }
