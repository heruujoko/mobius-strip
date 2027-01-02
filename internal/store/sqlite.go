package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	_ "modernc.org/sqlite"
)

const tsFormat = "2006-01-02T15:04:05.000000000Z"

var (
	ErrNotFound      = errors.New("record not found")
	ErrLockConflict  = errors.New("advisory lock conflict")
	ErrProjectFrozen = errors.New("project is frozen")
	ErrProjectExists = errors.New("project already exists")
)

type LockConflictError struct {
	Lock domain.AdvisoryLock
}

func (e *LockConflictError) Error() string {
	return fmt.Sprintf("advisory lock conflict on %q: held by session %q (task %q) until %s",
		e.Lock.ResourceKey, e.Lock.OwnerSession, e.Lock.TaskID, e.Lock.ExpiresAt.UTC().Format(time.RFC3339))
}

func (e *LockConflictError) Is(target error) bool {
	return target == ErrLockConflict
}

type Store struct {
	db *sql.DB
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	topic TEXT NOT NULL,
	type TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	correlation_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS signals (
	id TEXT PRIMARY KEY,
	idempotency_key TEXT NOT NULL UNIQUE,
	source TEXT NOT NULL,
	source_ref TEXT NOT NULL,
	kind TEXT NOT NULL,
	severity_hint TEXT NOT NULL,
	status TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_signals_status ON signals(status);

CREATE TABLE IF NOT EXISTS outer_runs (
 id TEXT PRIMARY KEY,
 ingester TEXT NOT NULL,
 kind TEXT NOT NULL,
 status TEXT NOT NULL,
 started_at TEXT NOT NULL,
 payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_outer_runs_started_at ON outer_runs(started_at);

CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE COLLATE NOCASE,
	description TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT 'inherit',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS candidates (
	id TEXT PRIMARY KEY,
	status TEXT NOT NULL,
	priority INTEGER NOT NULL,
	rationale TEXT NOT NULL,
	signal_ids_json TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_candidates_status ON candidates(status);

CREATE TABLE IF NOT EXISTS approvals (
	id TEXT PRIMARY KEY,
	candidate_id TEXT NOT NULL,
	status TEXT NOT NULL,
	reminder_count INTEGER NOT NULL DEFAULT 0,
	last_reminded_at TEXT,
	expires_at TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_approvals_status ON approvals(status);
CREATE INDEX IF NOT EXISTS idx_approvals_candidate ON approvals(candidate_id, status);
CREATE INDEX IF NOT EXISTS idx_approvals_expires ON approvals(status, expires_at);

CREATE TABLE IF NOT EXISTS work_items (
	id TEXT PRIMARY KEY,
	candidate_id TEXT NOT NULL,
	status TEXT NOT NULL,
	title TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_work_items_status ON work_items(status);

CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	work_item_id TEXT NOT NULL,
	status TEXT NOT NULL,
	size TEXT NOT NULL,
	priority INTEGER NOT NULL,
	depends_on_json TEXT NOT NULL,
	arsenal_id TEXT NOT NULL,
	session_id TEXT NOT NULL,
	repo_root TEXT NOT NULL,
	branch TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tasks_work_item ON tasks(work_item_id);
CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status);

CREATE TABLE IF NOT EXISTS deliveries (
	id TEXT PRIMARY KEY,
	idempotency_key TEXT NOT NULL UNIQUE,
	work_item_id TEXT NOT NULL,
	status TEXT NOT NULL,
	deploy_slot_state TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	session_id TEXT PRIMARY KEY,
	harness TEXT NOT NULL,
	mode TEXT NOT NULL,
	role TEXT NOT NULL,
	arsenal_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	repo_root TEXT NOT NULL,
	branch TEXT NOT NULL,
	active_files_json TEXT NOT NULL,
	last_seen_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS mailbox_messages (
	id TEXT PRIMARY KEY,
	to_session TEXT NOT NULL,
	from_actor TEXT NOT NULL,
	urgency TEXT NOT NULL,
	body TEXT NOT NULL,
	delivered_at TEXT,
	acked_at TEXT,
	expires_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mailbox_to_session ON mailbox_messages(to_session, delivered_at, urgency, created_at);

CREATE TABLE IF NOT EXISTS advisory_locks (
	resource_key TEXT PRIMARY KEY,
	owner_session TEXT NOT NULL,
	task_id TEXT NOT NULL,
	expires_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS dead_letters (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	last_error TEXT NOT NULL,
	attempts INTEGER NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS processed_intents (
	idempotency_key TEXT PRIMARY KEY,
	created_at TEXT NOT NULL
);
`

func Open(dbPath string) (*Store, error) {
	if dbPath == "" {
		return nil, errors.New("dbPath must not be empty")
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %q: %w", p, err)
		}
	}

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if err := ensureApprovalColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate approvals schema: %w", err)
	}
	if err := migrateLegacyIngesterNames(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate legacy ingester names: %w", err)
	}

	return &Store{db: db}, nil
}

func migrateLegacyIngesterNames(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`UPDATE outer_runs
		 SET ingester = 'github',
		     payload_json = json_set(payload_json, '$.ingester', 'github')
		 WHERE ingester = 'github-issues' OR json_extract(payload_json, '$.ingester') = 'github-issues'`,
	); err != nil {
		return fmt.Errorf("migrate outer_runs: %w", err)
	}

	rows, err := tx.Query(
		`SELECT id, idempotency_key, payload_json
		 FROM signals
		 WHERE idempotency_key LIKE 'ingester:github-issues:%'
		    OR json_extract(payload_json, '$.ingester') = 'github-issues'`,
	)
	if err != nil {
		return fmt.Errorf("query legacy signals: %w", err)
	}
	type legacyRow struct {
		id      string
		key     string
		payload string
	}
	var legacy []legacyRow
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.id, &r.key, &r.payload); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan legacy signal: %w", err)
		}
		legacy = append(legacy, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate legacy signals: %w", err)
	}
	_ = rows.Close()

	for _, r := range legacy {
		newKey := r.key
		if rest, ok := strings.CutPrefix(r.key, "ingester:github-issues:"); ok {
			newKey = "ingester:github:" + rest
		}
		var collisionID string
		err := tx.QueryRow(
			`SELECT id FROM signals WHERE idempotency_key = ? AND id <> ? LIMIT 1`,
			newKey, r.id,
		).Scan(&collisionID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check signal collision %q: %w", newKey, err)
		}
		if err == nil {
			// A canonical ingester:github:<ref> row already exists; drop the superseded legacy duplicate.
			if _, err := tx.Exec(`DELETE FROM signals WHERE id = ?`, r.id); err != nil {
				return fmt.Errorf("delete superseded legacy signal %s: %w", r.id, err)
			}
			continue
		}
		if _, err := tx.Exec(
			`UPDATE signals
			 SET idempotency_key = ?,
			     payload_json = json_set(payload_json, '$.ingester', 'github', '$.idempotency_key', ?)
			 WHERE id = ?`,
			newKey, newKey, r.id,
		); err != nil {
			return fmt.Errorf("update legacy signal %s: %w", r.id, err)
		}
	}

	return tx.Commit()
}

func ensureApprovalColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(approvals)`)
	if err != nil {
		return err
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	if !cols["reminder_count"] {
		if _, err := db.Exec(`ALTER TABLE approvals ADD COLUMN reminder_count INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !cols["last_reminded_at"] {
		if _, err := db.Exec(`ALTER TABLE approvals ADD COLUMN last_reminded_at TEXT`); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func formatTime(t time.Time) string {
	return t.UTC().Format(tsFormat)
}

func parseTime(raw string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, raw)
}

func formatNullTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(*t), Valid: true}
}

func parseNullTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func rawJSONOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

func (s *Store) AppendEvent(ctx context.Context, ev domain.Event) (domain.Event, error) {
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	} else {
		ev.CreatedAt = ev.CreatedAt.UTC()
	}
	payloadStr := rawJSONOrEmpty(ev.Payload)
	ev.Payload = json.RawMessage(payloadStr)

	res, err := s.db.ExecContext(ctx,
		`INSERT INTO events (topic, type, actor_id, correlation_id, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		ev.Topic, ev.Type, ev.ActorID, ev.CorrelationID, payloadStr, formatTime(ev.CreatedAt),
	)
	if err != nil {
		return domain.Event{}, fmt.Errorf("append event: %w", err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return domain.Event{}, fmt.Errorf("event last insert id: %w", err)
	}
	ev.Seq = seq
	return ev, nil
}

func (s *Store) EventsSince(ctx context.Context, sinceSeq int64, limit int) ([]domain.Event, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if limit > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT seq, topic, type, actor_id, correlation_id, payload_json, created_at
			 FROM events WHERE seq > ? ORDER BY seq ASC LIMIT ?`,
			sinceSeq, limit,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT seq, topic, type, actor_id, correlation_id, payload_json, created_at
			 FROM events WHERE seq > ? ORDER BY seq ASC`,
			sinceSeq,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("query events: %w", err)
	}
	defer rows.Close()

	var events []domain.Event
	for rows.Next() {
		var (
			ev         domain.Event
			payloadStr string
			createdStr string
		)
		if err := rows.Scan(&ev.Seq, &ev.Topic, &ev.Type, &ev.ActorID, &ev.CorrelationID, &payloadStr, &createdStr); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse event created_at: %w", err)
		}
		ev.Payload = json.RawMessage(payloadStr)
		ev.CreatedAt = t
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate events: %w", err)
	}
	return events, nil
}

func (s *Store) LatestEventSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("latest event seq: %w", err)
	}
	return seq, nil
}

func (s *Store) InsertSignal(ctx context.Context, sig domain.SignalIn) (domain.SignalIn, bool, error) {
	if sig.Status == "" {
		sig.Status = domain.SignalIngested
	}
	if sig.ReceivedAt.IsZero() {
		sig.ReceivedAt = time.Now().UTC()
	} else {
		sig.ReceivedAt = sig.ReceivedAt.UTC()
	}

	payloadBytes, err := json.Marshal(sig)
	if err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("marshal signal: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("begin insert signal tx: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO signals (id, idempotency_key, source, source_ref, kind, severity_hint, status, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sig.ID, sig.IdempotencyKey, sig.Source, sig.SourceRef, string(sig.Kind),
		string(sig.SeverityHint), string(sig.Status), string(payloadBytes), formatTime(sig.ReceivedAt),
	)
	if err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("insert signal: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("signal rows affected: %w", err)
	}

	if affected == 1 {
		if err := tx.Commit(); err != nil {
			return domain.SignalIn{}, false, fmt.Errorf("commit signal: %w", err)
		}
		return sig, true, nil
	}

	var existingPayload string
	if err := tx.QueryRowContext(ctx,
		`SELECT payload_json FROM signals WHERE idempotency_key = ?`, sig.IdempotencyKey,
	).Scan(&existingPayload); err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("fetch existing signal by idempotency_key: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("commit signal lookup: %w", err)
	}

	var existing domain.SignalIn
	if err := json.Unmarshal([]byte(existingPayload), &existing); err != nil {
		return domain.SignalIn{}, false, fmt.Errorf("unmarshal existing signal: %w", err)
	}
	return existing, false, nil
}

func (s *Store) GetSignal(ctx context.Context, id string) (domain.SignalIn, error) {
	var payloadStr string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE id = ?`, id).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SignalIn{}, ErrNotFound
	}
	if err != nil {
		return domain.SignalIn{}, fmt.Errorf("get signal: %w", err)
	}
	var sig domain.SignalIn
	if err := json.Unmarshal([]byte(payloadStr), &sig); err != nil {
		return domain.SignalIn{}, fmt.Errorf("unmarshal signal: %w", err)
	}
	return sig, nil
}

func (s *Store) GetSignalsByIDs(ctx context.Context, ids []string) (map[string]domain.SignalIn, error) {
	out := make(map[string]domain.SignalIn)
	if len(ids) == 0 {
		return out, nil
	}
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		unique = append(unique, trimmed)
	}
	if len(unique) == 0 {
		return out, nil
	}

	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := start + chunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		query := fmt.Sprintf(`SELECT payload_json FROM signals WHERE id IN (%s)`, strings.Join(placeholders, ","))
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("get signals by ids: %w", err)
		}
		for rows.Next() {
			var payloadStr string
			if err := rows.Scan(&payloadStr); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan signal: %w", err)
			}
			var sig domain.SignalIn
			if err := json.Unmarshal([]byte(payloadStr), &sig); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("unmarshal signal: %w", err)
			}
			out[sig.ID] = sig
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate signals by ids: %w", err)
		}
		_ = rows.Close()
	}
	return out, nil
}

func (s *Store) ListSignals(ctx context.Context, statusFilter string) ([]domain.SignalIn, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM signals WHERE status = ? ORDER BY created_at ASC, id ASC`,
			statusFilter,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM signals ORDER BY created_at ASC, id ASC`,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("list signals: %w", err)
	}
	defer rows.Close()

	var out []domain.SignalIn
	for rows.Next() {
		var payloadStr string
		if err := rows.Scan(&payloadStr); err != nil {
			return nil, fmt.Errorf("scan signal: %w", err)
		}
		var sig domain.SignalIn
		if err := json.Unmarshal([]byte(payloadStr), &sig); err != nil {
			return nil, fmt.Errorf("unmarshal signal: %w", err)
		}
		out = append(out, sig)
	}
	return out, rows.Err()
}

func (s *Store) UpdateSignalStatus(ctx context.Context, id string, status domain.SignalStatus) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update signal tx: %w", err)
	}
	defer tx.Rollback()

	var payloadStr string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE id = ?`, id).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("select signal for update: %w", err)
	}

	var sig domain.SignalIn
	if err := json.Unmarshal([]byte(payloadStr), &sig); err != nil {
		return fmt.Errorf("unmarshal signal for update: %w", err)
	}
	sig.Status = status
	updatedBytes, err := json.Marshal(sig)
	if err != nil {
		return fmt.Errorf("marshal updated signal: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE signals SET status = ?, payload_json = ? WHERE id = ?`,
		string(status), string(updatedBytes), id,
	); err != nil {
		return fmt.Errorf("update signal status: %w", err)
	}
	return tx.Commit()
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func upsertCandidateExec(ctx context.Context, ex execer, c domain.Candidate) error {
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = now
	}
	signalIDsBytes, err := json.Marshal(c.SignalIDs)
	if err != nil {
		return fmt.Errorf("marshal candidate signal_ids: %w", err)
	}
	payloadBytes, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("marshal candidate: %w", err)
	}

	_, err = ex.ExecContext(ctx,
		`INSERT INTO candidates (id, status, priority, rationale, signal_ids_json, payload_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   status = excluded.status,
		   priority = excluded.priority,
		   rationale = excluded.rationale,
		   signal_ids_json = excluded.signal_ids_json,
		   payload_json = excluded.payload_json,
		   updated_at = excluded.updated_at`,
		c.ID, string(c.Status), c.Priority, c.Rationale, string(signalIDsBytes),
		string(payloadBytes), formatTime(c.CreatedAt), formatTime(c.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("save candidate: %w", err)
	}
	return nil
}

func (s *Store) SaveCandidate(ctx context.Context, c domain.Candidate) error {
	return upsertCandidateExec(ctx, s.db, c)
}

func (s *Store) GetCandidate(ctx context.Context, id string) (domain.Candidate, error) {
	var payloadStr string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM candidates WHERE id = ?`, id).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Candidate{}, ErrNotFound
	}
	if err != nil {
		return domain.Candidate{}, fmt.Errorf("get candidate: %w", err)
	}
	var c domain.Candidate
	if err := json.Unmarshal([]byte(payloadStr), &c); err != nil {
		return domain.Candidate{}, fmt.Errorf("unmarshal candidate: %w", err)
	}
	return c, nil
}

func (s *Store) ListCandidates(ctx context.Context, statusFilter string) ([]domain.Candidate, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM candidates WHERE status = ? ORDER BY priority DESC, created_at ASC, id ASC`,
			statusFilter,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM candidates ORDER BY priority DESC, created_at ASC, id ASC`,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("list candidates: %w", err)
	}
	defer rows.Close()

	var out []domain.Candidate
	for rows.Next() {
		var payloadStr string
		if err := rows.Scan(&payloadStr); err != nil {
			return nil, fmt.Errorf("scan candidate: %w", err)
		}
		var c domain.Candidate
		if err := json.Unmarshal([]byte(payloadStr), &c); err != nil {
			return nil, fmt.Errorf("unmarshal candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func upsertApprovalExec(ctx context.Context, ex execer, a domain.ApprovalRequest) error {
	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = now
	}
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = now
	}
	payloadBytes, err := json.Marshal(a)
	if err != nil {
		return fmt.Errorf("marshal approval: %w", err)
	}

	_, err = ex.ExecContext(ctx,
		`INSERT INTO approvals (id, candidate_id, status, reminder_count, last_reminded_at, expires_at, payload_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   candidate_id = excluded.candidate_id,
		   status = excluded.status,
		   reminder_count = excluded.reminder_count,
		   last_reminded_at = excluded.last_reminded_at,
		   expires_at = excluded.expires_at,
		   payload_json = excluded.payload_json,
		   updated_at = excluded.updated_at`,
		a.ID, a.CandidateID, string(a.Status), a.ReminderCount, formatNullTime(a.LastRemindedAt),
		formatTime(a.ExpiresAt), string(payloadBytes), formatTime(a.CreatedAt), formatTime(a.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("save approval: %w", err)
	}
	return nil
}

func (s *Store) SaveApproval(ctx context.Context, a domain.ApprovalRequest) error {
	return upsertApprovalExec(ctx, s.db, a)
}

func (s *Store) CommitApprovalDecisionTx(ctx context.Context, app domain.ApprovalRequest, cand domain.Candidate, wi *domain.WorkItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin approval decision tx: %w", err)
	}
	defer tx.Rollback()

	if err := upsertApprovalExec(ctx, tx, app); err != nil {
		return err
	}
	if err := upsertCandidateExec(ctx, tx, cand); err != nil {
		return err
	}
	if wi != nil {
		if err := upsertWorkItemExec(ctx, tx, *wi); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit approval decision tx: %w", err)
	}
	return nil
}

func (s *Store) GetApproval(ctx context.Context, id string) (domain.ApprovalRequest, error) {
	var payloadStr string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM approvals WHERE id = ?`, id).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ApprovalRequest{}, ErrNotFound
	}
	if err != nil {
		return domain.ApprovalRequest{}, fmt.Errorf("get approval: %w", err)
	}
	var a domain.ApprovalRequest
	if err := json.Unmarshal([]byte(payloadStr), &a); err != nil {
		return domain.ApprovalRequest{}, fmt.Errorf("unmarshal approval: %w", err)
	}
	return a, nil
}

func (s *Store) GetPendingApprovalByCandidate(ctx context.Context, candidateID string) (domain.ApprovalRequest, error) {
	var payloadStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT payload_json FROM approvals WHERE candidate_id = ? AND status = ? ORDER BY created_at DESC, id DESC LIMIT 1`,
		candidateID, string(domain.ApprovalPending),
	).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ApprovalRequest{}, ErrNotFound
	}
	if err != nil {
		return domain.ApprovalRequest{}, fmt.Errorf("get pending approval by candidate: %w", err)
	}
	var a domain.ApprovalRequest
	if err := json.Unmarshal([]byte(payloadStr), &a); err != nil {
		return domain.ApprovalRequest{}, fmt.Errorf("unmarshal approval: %w", err)
	}
	return a, nil
}

func (s *Store) ListApprovals(ctx context.Context, statusFilter string) ([]domain.ApprovalRequest, error) {
	return s.ListApprovalsPaged(ctx, statusFilter, 0, 0)
}

func (s *Store) ListApprovalsPaged(ctx context.Context, statusFilter string, limit, offset int) ([]domain.ApprovalRequest, error) {
	if offset < 0 {
		offset = 0
	}
	var (
		sb   strings.Builder
		args []any
	)
	sb.WriteString(`SELECT payload_json FROM approvals`)
	if statusFilter != "" {
		sb.WriteString(` WHERE status = ?`)
		args = append(args, statusFilter)
	}
	sb.WriteString(` ORDER BY created_at ASC, id ASC`)
	if limit > 0 {
		sb.WriteString(` LIMIT ? OFFSET ?`)
		args = append(args, limit, offset)
	} else if offset > 0 {
		sb.WriteString(` LIMIT -1 OFFSET ?`)
		args = append(args, offset)
	}
	rows, err := s.db.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	defer rows.Close()
	return scanApprovals(rows)
}

func (s *Store) ListPendingApprovalsDue(ctx context.Context, now time.Time, reminderCutoff *time.Time, maxReminders int) ([]domain.ApprovalRequest, error) {
	nowStr := formatTime(now.UTC())
	var (
		rows *sql.Rows
		err  error
	)
	if reminderCutoff != nil && maxReminders > 0 {
		cutoffStr := formatTime(reminderCutoff.UTC())
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM approvals
			 WHERE (status = 'pending' AND expires_at <= ?)
			    OR (status = 'pending' AND reminder_count < ? AND COALESCE(last_reminded_at, created_at) <= ?)
			 ORDER BY created_at ASC, id ASC`,
			nowStr, maxReminders, cutoffStr,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM approvals
			 WHERE status = 'pending' AND expires_at <= ?
			 ORDER BY created_at ASC, id ASC`,
			nowStr,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("list pending approvals due: %w", err)
	}
	defer rows.Close()
	return scanApprovals(rows)
}

func scanApprovals(rows *sql.Rows) ([]domain.ApprovalRequest, error) {
	var out []domain.ApprovalRequest
	for rows.Next() {
		var payloadStr string
		if err := rows.Scan(&payloadStr); err != nil {
			return nil, fmt.Errorf("scan approval: %w", err)
		}
		var a domain.ApprovalRequest
		if err := json.Unmarshal([]byte(payloadStr), &a); err != nil {
			return nil, fmt.Errorf("unmarshal approval: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func upsertWorkItemExec(ctx context.Context, ex execer, w domain.WorkItem) error {
	now := time.Now().UTC()
	if w.CreatedAt.IsZero() {
		w.CreatedAt = now
	}
	if w.UpdatedAt.IsZero() {
		w.UpdatedAt = now
	}
	payloadBytes, err := json.Marshal(w)
	if err != nil {
		return fmt.Errorf("marshal work item: %w", err)
	}

	_, err = ex.ExecContext(ctx,
		`INSERT INTO work_items (id, candidate_id, status, title, payload_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   candidate_id = excluded.candidate_id,
		   status = excluded.status,
		   title = excluded.title,
		   payload_json = excluded.payload_json,
		   updated_at = excluded.updated_at`,
		w.ID, w.CandidateID, string(w.Status), w.Title, string(payloadBytes),
		formatTime(w.CreatedAt), formatTime(w.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("save work item: %w", err)
	}
	return nil
}

func (s *Store) SaveWorkItem(ctx context.Context, w domain.WorkItem) error {
	return upsertWorkItemExec(ctx, s.db, w)
}

func (s *Store) GetWorkItem(ctx context.Context, id string) (domain.WorkItem, error) {
	var payloadStr string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM work_items WHERE id = ?`, id).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.WorkItem{}, ErrNotFound
	}
	if err != nil {
		return domain.WorkItem{}, fmt.Errorf("get work item: %w", err)
	}
	var w domain.WorkItem
	if err := json.Unmarshal([]byte(payloadStr), &w); err != nil {
		return domain.WorkItem{}, fmt.Errorf("unmarshal work item: %w", err)
	}
	return w, nil
}

func (s *Store) ListWorkItems(ctx context.Context, statusFilter string) ([]domain.WorkItem, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM work_items WHERE status = ? ORDER BY created_at ASC, id ASC`,
			statusFilter,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM work_items ORDER BY created_at ASC, id ASC`,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("list work items: %w", err)
	}
	defer rows.Close()

	var out []domain.WorkItem
	for rows.Next() {
		var payloadStr string
		if err := rows.Scan(&payloadStr); err != nil {
			return nil, fmt.Errorf("scan work item: %w", err)
		}
		var w domain.WorkItem
		if err := json.Unmarshal([]byte(payloadStr), &w); err != nil {
			return nil, fmt.Errorf("unmarshal work item: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) SaveTask(ctx context.Context, t domain.Task) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = now
	}
	depsBytes, err := json.Marshal(t.DependsOn)
	if err != nil {
		return fmt.Errorf("marshal task depends_on: %w", err)
	}
	payloadBytes, err := json.Marshal(t)
	if err != nil {
		return fmt.Errorf("marshal task: %w", err)
	}

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO tasks (id, work_item_id, status, size, priority, depends_on_json, arsenal_id, session_id, repo_root, branch, payload_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   work_item_id = excluded.work_item_id,
		   status = excluded.status,
		   size = excluded.size,
		   priority = excluded.priority,
		   depends_on_json = excluded.depends_on_json,
		   arsenal_id = excluded.arsenal_id,
		   session_id = excluded.session_id,
		   repo_root = excluded.repo_root,
		   branch = excluded.branch,
		   payload_json = excluded.payload_json,
		   updated_at = excluded.updated_at`,
		t.ID, t.WorkItemID, string(t.Status), string(t.Size), t.Priority,
		string(depsBytes), t.ArsenalID, t.SessionID, t.RepoRoot, t.Branch,
		string(payloadBytes), formatTime(t.CreatedAt), formatTime(t.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("save task: %w", err)
	}
	return nil
}

func (s *Store) GetTask(ctx context.Context, id string) (domain.Task, error) {
	var payloadStr string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, id).Scan(&payloadStr)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, ErrNotFound
	}
	if err != nil {
		return domain.Task{}, fmt.Errorf("get task: %w", err)
	}
	var t domain.Task
	if err := json.Unmarshal([]byte(payloadStr), &t); err != nil {
		return domain.Task{}, fmt.Errorf("unmarshal task: %w", err)
	}
	return t, nil
}

func (s *Store) ListTasksByWorkItem(ctx context.Context, workItemID string) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT payload_json FROM tasks WHERE work_item_id = ? ORDER BY priority DESC, created_at ASC, id ASC`,
		workItemID,
	)
	if err != nil {
		return nil, fmt.Errorf("list tasks by work item: %w", err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

func (s *Store) ListTasks(ctx context.Context, statusFilter string) ([]domain.Task, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM tasks WHERE status = ? ORDER BY priority DESC, created_at ASC, id ASC`,
			statusFilter,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT payload_json FROM tasks ORDER BY priority DESC, created_at ASC, id ASC`,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

func scanTasks(rows *sql.Rows) ([]domain.Task, error) {
	var out []domain.Task
	for rows.Next() {
		var payloadStr string
		if err := rows.Scan(&payloadStr); err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		var t domain.Task
		if err := json.Unmarshal([]byte(payloadStr), &t); err != nil {
			return nil, fmt.Errorf("unmarshal task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) InsertDelivery(ctx context.Context, d domain.Delivery) (domain.Delivery, bool, error) {
	now := time.Now().UTC()
	if d.CompletedAt.IsZero() {
		d.CompletedAt = now
	}
	payloadBytes, err := json.Marshal(d)
	if err != nil {
		return domain.Delivery{}, false, fmt.Errorf("marshal delivery: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Delivery{}, false, fmt.Errorf("begin insert delivery tx: %w", err)
	}
	defer tx.Rollback()

	ts := formatTime(now)
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO deliveries (id, idempotency_key, work_item_id, status, deploy_slot_state, payload_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.IdempotencyKey, d.WorkItemID, string(d.Status), string(d.DeploySlotState),
		string(payloadBytes), ts, ts,
	)
	if err != nil {
		return domain.Delivery{}, false, fmt.Errorf("insert delivery: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return domain.Delivery{}, false, fmt.Errorf("delivery rows affected: %w", err)
	}
	if affected == 1 {
		if err := tx.Commit(); err != nil {
			return domain.Delivery{}, false, fmt.Errorf("commit delivery: %w", err)
		}
		return d, true, nil
	}

	var existingPayload string
	if err := tx.QueryRowContext(ctx,
		`SELECT payload_json FROM deliveries WHERE idempotency_key = ?`, d.IdempotencyKey,
	).Scan(&existingPayload); err != nil {
		return domain.Delivery{}, false, fmt.Errorf("fetch existing delivery: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.Delivery{}, false, fmt.Errorf("commit delivery lookup: %w", err)
	}

	var existing domain.Delivery
	if err := json.Unmarshal([]byte(existingPayload), &existing); err != nil {
		return domain.Delivery{}, false, fmt.Errorf("unmarshal existing delivery: %w", err)
	}
	return existing, false, nil
}

func (s *Store) UpdateDelivery(ctx context.Context, d domain.Delivery) error {
	payloadBytes, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("marshal delivery: %w", err)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE deliveries SET status = ?, deploy_slot_state = ?, payload_json = ?, updated_at = ? WHERE id = ?`,
		string(d.Status), string(d.DeploySlotState), string(payloadBytes), formatTime(time.Now().UTC()), d.ID,
	)
	if err != nil {
		return fmt.Errorf("update delivery: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update delivery rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListDeliveries(ctx context.Context) ([]domain.Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT payload_json FROM deliveries ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	defer rows.Close()

	var out []domain.Delivery
	for rows.Next() {
		var payloadStr string
		if err := rows.Scan(&payloadStr); err != nil {
			return nil, fmt.Errorf("scan delivery: %w", err)
		}
		var d domain.Delivery
		if err := json.Unmarshal([]byte(payloadStr), &d); err != nil {
			return nil, fmt.Errorf("unmarshal delivery: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) UpsertSession(ctx context.Context, sess domain.SessionBinding) error {
	if sess.LastSeenAt.IsZero() {
		sess.LastSeenAt = time.Now().UTC()
	}
	activeFiles := sess.ActiveFiles
	if activeFiles == nil {
		activeFiles = []string{}
	}
	filesBytes, err := json.Marshal(activeFiles)
	if err != nil {
		return fmt.Errorf("marshal session active_files: %w", err)
	}

	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (session_id, harness, mode, role, arsenal_id, task_id, repo_root, branch, active_files_json, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET
		   harness = excluded.harness,
		   mode = excluded.mode,
		   role = excluded.role,
		   arsenal_id = excluded.arsenal_id,
		   task_id = excluded.task_id,
		   repo_root = excluded.repo_root,
		   branch = excluded.branch,
		   active_files_json = excluded.active_files_json,
		   last_seen_at = excluded.last_seen_at`,
		sess.SessionID, sess.Harness, string(sess.Mode), string(sess.Role),
		sess.ArsenalID, sess.TaskID, sess.RepoRoot, sess.Branch,
		string(filesBytes), formatTime(sess.LastSeenAt),
	)
	if err != nil {
		return fmt.Errorf("upsert session: %w", err)
	}
	return nil
}

func (s *Store) GetSession(ctx context.Context, sessionID string) (domain.SessionBinding, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT session_id, harness, mode, role, arsenal_id, task_id, repo_root, branch, active_files_json, last_seen_at
		 FROM sessions WHERE session_id = ?`,
		sessionID,
	)
	sess, err := scanSessionRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SessionBinding{}, ErrNotFound
	}
	if err != nil {
		return domain.SessionBinding{}, fmt.Errorf("get session: %w", err)
	}
	return sess, nil
}

func (s *Store) ListActiveSessions(ctx context.Context, staleBefore time.Time) ([]domain.SessionBinding, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT session_id, harness, mode, role, arsenal_id, task_id, repo_root, branch, active_files_json, last_seen_at
		 FROM sessions WHERE last_seen_at >= ? ORDER BY last_seen_at DESC, session_id ASC`,
		formatTime(staleBefore),
	)
	if err != nil {
		return nil, fmt.Errorf("list active sessions: %w", err)
	}
	defer rows.Close()

	var out []domain.SessionBinding
	for rows.Next() {
		sess, err := scanSessionRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSessionRow(r rowScanner) (domain.SessionBinding, error) {
	var (
		sess       domain.SessionBinding
		mode       string
		role       string
		filesJSON  string
		lastSeenAt string
	)
	if err := r.Scan(
		&sess.SessionID, &sess.Harness, &mode, &role,
		&sess.ArsenalID, &sess.TaskID, &sess.RepoRoot, &sess.Branch,
		&filesJSON, &lastSeenAt,
	); err != nil {
		return domain.SessionBinding{}, err
	}
	sess.Mode = domain.SessionMode(mode)
	sess.Role = domain.SessionRole(role)
	if filesJSON != "" {
		if err := json.Unmarshal([]byte(filesJSON), &sess.ActiveFiles); err != nil {
			return domain.SessionBinding{}, fmt.Errorf("unmarshal active_files: %w", err)
		}
	}
	t, err := parseTime(lastSeenAt)
	if err != nil {
		return domain.SessionBinding{}, fmt.Errorf("parse last_seen_at: %w", err)
	}
	sess.LastSeenAt = t
	return sess, nil
}

func (s *Store) EnqueueMessage(ctx context.Context, msg domain.MailboxMessage) error {
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO mailbox_messages (id, to_session, from_actor, urgency, body, delivered_at, acked_at, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.ID, msg.ToSession, msg.FromActor, string(msg.Urgency), msg.Body,
		formatNullTime(msg.DeliveredAt), formatNullTime(msg.AckedAt), formatNullTime(msg.ExpiresAt),
		formatTime(msg.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("enqueue message: %w", err)
	}
	return nil
}

func (s *Store) PopNextUrgent(ctx context.Context, sessionID string, now time.Time) (*domain.MailboxMessage, error) {
	return s.PopNextUrgentByUrgencies(ctx, sessionID, []domain.Urgency{domain.UrgencyPreempt, domain.UrgencySteer}, now)
}

func (s *Store) PopNextUrgentByUrgencies(ctx context.Context, sessionID string, urgencies []domain.Urgency, now time.Time) (*domain.MailboxMessage, error) {
	if len(urgencies) == 0 {
		return nil, nil
	}

	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)

	placeholders := make([]string, len(urgencies))
	args := make([]any, 0, len(urgencies)+2)
	args = append(args, sessionID)
	for i, u := range urgencies {
		placeholders[i] = "?"
		args = append(args, string(u))
	}
	args = append(args, nowStr)

	query := fmt.Sprintf(
		`SELECT id, to_session, from_actor, urgency, body, delivered_at, acked_at, expires_at, created_at
		 FROM mailbox_messages
		 WHERE to_session = ?
		   AND urgency IN (%s)
		   AND delivered_at IS NULL
		   AND acked_at IS NULL
		   AND (expires_at IS NULL OR expires_at > ?)
		 ORDER BY CASE urgency WHEN 'preempt' THEN 1 WHEN 'steer' THEN 2 ELSE 99 END ASC,
		          created_at ASC, id ASC
		 LIMIT 1`,
		strings.Join(placeholders, ","),
	)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pop urgent tx: %w", err)
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, query, args...)

	msg, err := scanMailboxRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("select urgent message: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE mailbox_messages SET delivered_at = ? WHERE id = ?`,
		nowStr, msg.ID,
	); err != nil {
		return nil, fmt.Errorf("mark urgent message delivered: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pop urgent: %w", err)
	}

	msg.DeliveredAt = &nowUTC
	return &msg, nil
}

func (s *Store) ListInbox(ctx context.Context, sessionID string, includeAcked bool) ([]domain.MailboxMessage, error) {
	query := `SELECT id, to_session, from_actor, urgency, body, delivered_at, acked_at, expires_at, created_at
		FROM mailbox_messages WHERE to_session = ?`
	if !includeAcked {
		query += ` AND acked_at IS NULL`
	}
	query += ` ORDER BY created_at ASC, id ASC`

	rows, err := s.db.QueryContext(ctx, query, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list inbox: %w", err)
	}
	defer rows.Close()

	var out []domain.MailboxMessage
	for rows.Next() {
		msg, err := scanMailboxRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan mailbox message: %w", err)
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func (s *Store) AckMessages(ctx context.Context, sessionID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	nowStr := formatTime(time.Now().UTC())
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+3)
	args = append(args, nowStr, nowStr, sessionID)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	query := fmt.Sprintf(
		`UPDATE mailbox_messages
		 SET acked_at = ?, delivered_at = COALESCE(delivered_at, ?)
		 WHERE to_session = ? AND id IN (%s)`,
		strings.Join(placeholders, ","),
	)
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("ack messages: %w", err)
	}
	return nil
}

func scanMailboxRow(r rowScanner) (domain.MailboxMessage, error) {
	var (
		msg         domain.MailboxMessage
		urgency     string
		deliveredAt sql.NullString
		ackedAt     sql.NullString
		expiresAt   sql.NullString
		createdAt   string
	)
	if err := r.Scan(
		&msg.ID, &msg.ToSession, &msg.FromActor, &urgency, &msg.Body,
		&deliveredAt, &ackedAt, &expiresAt, &createdAt,
	); err != nil {
		return domain.MailboxMessage{}, err
	}
	msg.Urgency = domain.Urgency(urgency)
	var err error
	if msg.DeliveredAt, err = parseNullTime(deliveredAt); err != nil {
		return domain.MailboxMessage{}, fmt.Errorf("parse delivered_at: %w", err)
	}
	if msg.AckedAt, err = parseNullTime(ackedAt); err != nil {
		return domain.MailboxMessage{}, fmt.Errorf("parse acked_at: %w", err)
	}
	if msg.ExpiresAt, err = parseNullTime(expiresAt); err != nil {
		return domain.MailboxMessage{}, fmt.Errorf("parse expires_at: %w", err)
	}
	if msg.CreatedAt, err = parseTime(createdAt); err != nil {
		return domain.MailboxMessage{}, fmt.Errorf("parse created_at: %w", err)
	}
	return msg, nil
}

func (s *Store) AcquireLock(ctx context.Context, resourceKey, ownerSession, taskID string, ttl time.Duration, now time.Time) error {
	nowUTC := now.UTC()
	expiresAt := nowUTC.Add(ttl)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin acquire lock tx: %w", err)
	}
	defer tx.Rollback()

	var (
		existing       domain.AdvisoryLock
		existingExpStr string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT resource_key, owner_session, task_id, expires_at FROM advisory_locks WHERE resource_key = ?`,
		resourceKey,
	).Scan(&existing.ResourceKey, &existing.OwnerSession, &existing.TaskID, &existingExpStr)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("query existing lock: %w", err)
	}
	if err == nil {
		exp, parseErr := parseTime(existingExpStr)
		if parseErr != nil {
			return fmt.Errorf("parse existing lock expires_at: %w", parseErr)
		}
		existing.ExpiresAt = exp
		if existing.ExpiresAt.After(nowUTC) && existing.OwnerSession != ownerSession {
			return &LockConflictError{Lock: existing}
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO advisory_locks (resource_key, owner_session, task_id, expires_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(resource_key) DO UPDATE SET
		   owner_session = excluded.owner_session,
		   task_id = excluded.task_id,
		   expires_at = excluded.expires_at`,
		resourceKey, ownerSession, taskID, formatTime(expiresAt),
	); err != nil {
		return fmt.Errorf("upsert advisory lock: %w", err)
	}

	return tx.Commit()
}

func (s *Store) ReleaseLocks(ctx context.Context, ownerSession string, resourceKeys []string) error {
	if len(resourceKeys) == 0 {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM advisory_locks WHERE owner_session = ?`, ownerSession,
		); err != nil {
			return fmt.Errorf("release all session locks: %w", err)
		}
		return nil
	}

	placeholders := make([]string, len(resourceKeys))
	args := make([]any, 0, len(resourceKeys)+1)
	args = append(args, ownerSession)
	for i, k := range resourceKeys {
		placeholders[i] = "?"
		args = append(args, k)
	}
	query := fmt.Sprintf(
		`DELETE FROM advisory_locks WHERE owner_session = ? AND resource_key IN (%s)`,
		strings.Join(placeholders, ","),
	)
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("release locks: %w", err)
	}
	return nil
}

func (s *Store) CheckLockConflict(ctx context.Context, resourceKey, sessionID string, now time.Time) (*domain.AdvisoryLock, error) {
	var (
		lock   domain.AdvisoryLock
		expStr string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT resource_key, owner_session, task_id, expires_at FROM advisory_locks WHERE resource_key = ?`,
		resourceKey,
	).Scan(&lock.ResourceKey, &lock.OwnerSession, &lock.TaskID, &expStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check lock conflict: %w", err)
	}
	exp, err := parseTime(expStr)
	if err != nil {
		return nil, fmt.Errorf("parse lock expires_at: %w", err)
	}
	lock.ExpiresAt = exp
	if !lock.ExpiresAt.After(now.UTC()) || lock.OwnerSession == sessionID {
		return nil, nil
	}
	return &lock, nil
}

func (s *Store) ListActiveLocks(ctx context.Context, now time.Time) ([]domain.AdvisoryLock, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT resource_key, owner_session, task_id, expires_at
		 FROM advisory_locks WHERE expires_at > ? ORDER BY resource_key ASC`,
		formatTime(now.UTC()),
	)
	if err != nil {
		return nil, fmt.Errorf("list active locks: %w", err)
	}
	defer rows.Close()

	var out []domain.AdvisoryLock
	for rows.Next() {
		var (
			lock   domain.AdvisoryLock
			expStr string
		)
		if err := rows.Scan(&lock.ResourceKey, &lock.OwnerSession, &lock.TaskID, &expStr); err != nil {
			return nil, fmt.Errorf("scan advisory lock: %w", err)
		}
		exp, err := parseTime(expStr)
		if err != nil {
			return nil, fmt.Errorf("parse lock expires_at: %w", err)
		}
		lock.ExpiresAt = exp
		out = append(out, lock)
	}
	return out, rows.Err()
}

func (s *Store) HasIntentIdempotency(ctx context.Context, key string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM processed_intents WHERE idempotency_key = ?`, key,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check intent idempotency: %w", err)
	}
	return true, nil
}

func (s *Store) RecordIntentIdempotency(ctx context.Context, key string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO processed_intents (idempotency_key, created_at) VALUES (?, ?)`,
		key, formatTime(time.Now().UTC()),
	)
	if err != nil {
		return false, fmt.Errorf("record intent idempotency: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("intent idempotency rows affected: %w", err)
	}
	return affected == 1, nil
}

func (s *Store) InsertDeadLetter(ctx context.Context, dl domain.DeadLetter) error {
	if dl.CreatedAt.IsZero() {
		dl.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO dead_letters (id, kind, payload_json, last_error, attempts, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		dl.ID, dl.Kind, rawJSONOrEmpty(dl.Payload), dl.LastError, dl.Attempts, formatTime(dl.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("insert dead letter: %w", err)
	}
	return nil
}

func (s *Store) ListDeadLetters(ctx context.Context) ([]domain.DeadLetter, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, payload_json, last_error, attempts, created_at FROM dead_letters ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list dead letters: %w", err)
	}
	defer rows.Close()

	var out []domain.DeadLetter
	for rows.Next() {
		var (
			dl         domain.DeadLetter
			payloadStr string
			createdStr string
		)
		if err := rows.Scan(&dl.ID, &dl.Kind, &payloadStr, &dl.LastError, &dl.Attempts, &createdStr); err != nil {
			return nil, fmt.Errorf("scan dead letter: %w", err)
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse dead letter created_at: %w", err)
		}
		dl.Payload = json.RawMessage(payloadStr)
		dl.CreatedAt = t
		out = append(out, dl)
	}
	return out, rows.Err()
}
