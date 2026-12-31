package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

func (s *Store) UpsertProblem(ctx context.Context, p domain.SignalIn) (domain.SignalIn, string, error) {
	p.IdempotencyKey = "ingester:" + p.Ingester + ":" + p.SourceRef
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SignalIn{}, "", fmt.Errorf("begin problem update: %w", err)
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE idempotency_key = ?`, p.IdempotencyKey).Scan(&raw)
	outcome := "new"
	if err == nil {
		var old domain.SignalIn
		if err = json.Unmarshal([]byte(raw), &old); err != nil {
			return domain.SignalIn{}, "", fmt.Errorf("decode existing problem: %w", err)
		}
		if old.Revision == p.Revision && old.Status != domain.SignalClosed {
			return old, "unchanged", nil
		}
		outcome = "changed"
		p.ID = old.ID
		p.ReceivedAt = old.ReceivedAt
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.SignalIn{}, "", fmt.Errorf("find problem: %w", err)
	}
	if p.ID == "" {
		var b [16]byte
		if _, err = rand.Read(b[:]); err != nil {
			return domain.SignalIn{}, "", fmt.Errorf("generate problem ID: %w", err)
		}
		p.ID = fmt.Sprintf("sig_%x", b)
	}
	if p.ReceivedAt.IsZero() {
		p.ReceivedAt = time.Now().UTC()
	} else {
		p.ReceivedAt = p.ReceivedAt.UTC()
	}
	p.Status = domain.SignalIngested
	p.Grade = ""
	p.GradeReason = ""
	payload, err := json.Marshal(p)
	if err != nil {
		return domain.SignalIn{}, "", fmt.Errorf("encode problem: %w", err)
	}
	if outcome == "new" {
		_, err = tx.ExecContext(ctx, `INSERT INTO signals (id,idempotency_key,source,source_ref,kind,severity_hint,status,payload_json,created_at) VALUES (?,?,?,?,?,?,?,?,?)`, p.ID, p.IdempotencyKey, p.Source, p.SourceRef, p.Kind, p.SeverityHint, p.Status, string(payload), formatTime(p.ReceivedAt))
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE signals SET source=?, source_ref=?, kind=?, severity_hint=?, status=?, payload_json=? WHERE id=?`, p.Source, p.SourceRef, p.Kind, p.SeverityHint, p.Status, string(payload), p.ID)
	}
	if err != nil {
		return domain.SignalIn{}, "", fmt.Errorf("save problem: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return domain.SignalIn{}, "", fmt.Errorf("commit problem: %w", err)
	}
	return p, outcome, nil
}

func (s *Store) CloseProblems(ctx context.Context, ingester string, refs []string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin closing problems: %w", err)
	}
	defer tx.Rollback()
	count := 0
	for _, ref := range refs {
		var raw string
		err = tx.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE idempotency_key=? AND status<>?`, "ingester:"+ingester+":"+ref, domain.SignalClosed).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("find problem to close: %w", err)
		}
		var p domain.SignalIn
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return 0, fmt.Errorf("decode problem to close: %w", err)
		}
		p.Status = domain.SignalClosed
		data, err := json.Marshal(p)
		if err != nil {
			return 0, fmt.Errorf("encode closed problem: %w", err)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE signals SET status=?,payload_json=? WHERE id=?`, p.Status, string(data), p.ID); err != nil {
			return 0, fmt.Errorf("close problem: %w", err)
		}
		count++
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit closed problems: %w", err)
	}
	return count, nil
}

func (s *Store) SetGrade(ctx context.Context, id, revision string, g domain.Grade, reason string) (bool, error) {
	if !g.Valid() {
		return false, fmt.Errorf("invalid grade; use P0 through P3")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin grading problem: %w", err)
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find problem to grade: %w", err)
	}
	var p domain.SignalIn
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return false, fmt.Errorf("decode problem to grade: %w", err)
	}
	if p.Revision != revision || p.Status == domain.SignalClosed || p.Ingester == "" {
		return false, nil
	}
	p.Grade = g
	p.GradeReason = reason
	data, err := json.Marshal(p)
	if err != nil {
		return false, fmt.Errorf("encode graded problem: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE signals SET payload_json=? WHERE id=?`, string(data), id); err != nil {
		return false, fmt.Errorf("save grade: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("commit grade: %w", err)
	}
	return true, nil
}

func (s *Store) ListProblems(ctx context.Context, ingester string) ([]domain.SignalIn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT payload_json FROM signals WHERE status<>? AND json_extract(payload_json,'$.ingester') IS NOT NULL AND (?='' OR json_extract(payload_json,'$.ingester')=?) ORDER BY created_at ASC,id ASC`, domain.SignalClosed, ingester, ingester)
	if err != nil {
		return nil, fmt.Errorf("list problems: %w", err)
	}
	defer rows.Close()
	var out []domain.SignalIn
	for rows.Next() {
		var raw string
		var p domain.SignalIn
		if err = rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scan problem: %w", err)
		}
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, fmt.Errorf("decode problem: %w", err)
		}
		out = append(out, p)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate problems: %w", err)
	}
	return out, nil
}

func (s *Store) SaveOuterRun(ctx context.Context, r domain.OuterRun) error {
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode outer run: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO outer_runs (id,ingester,kind,status,started_at,payload_json) VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET ingester=excluded.ingester,kind=excluded.kind,status=excluded.status,started_at=excluded.started_at,payload_json=excluded.payload_json`, r.ID, r.Ingester, r.Kind, r.Status, formatTime(r.StartedAt), string(data))
	if err != nil {
		return fmt.Errorf("save outer run: %w", err)
	}
	return nil
}

func (s *Store) ListOuterRuns(ctx context.Context, limit int) ([]domain.OuterRun, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT payload_json FROM outer_runs ORDER BY started_at DESC,id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list outer runs: %w", err)
	}
	defer rows.Close()
	var out []domain.OuterRun
	for rows.Next() {
		var raw string
		var r domain.OuterRun
		if err = rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scan outer run: %w", err)
		}
		if err = json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("decode outer run: %w", err)
		}
		out = append(out, r)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outer runs: %w", err)
	}
	return out, nil
}

func (s *Store) LastOuterRun(ctx context.Context, ingester, kind string) (*domain.OuterRun, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM outer_runs WHERE ingester=? AND kind=? ORDER BY started_at DESC,id DESC LIMIT 1`, ingester, kind).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find last outer run: %w", err)
	}
	var r domain.OuterRun
	if err = json.Unmarshal([]byte(raw), &r); err != nil {
		return nil, fmt.Errorf("decode last outer run: %w", err)
	}
	return &r, nil
}

// LastIngesterRun returns the most recently started run of either kind.
func (s *Store) LastIngesterRun(ctx context.Context, ingester string) (*domain.OuterRun, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM outer_runs WHERE ingester=? ORDER BY started_at DESC,rowid DESC LIMIT 1`, ingester).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find last ingester run: %w", err)
	}
	var run domain.OuterRun
	if err = json.Unmarshal([]byte(raw), &run); err != nil {
		return nil, fmt.Errorf("decode last ingester run: %w", err)
	}
	return &run, nil
}

func (s *Store) CountOuterRunsSince(ctx context.Context, t time.Time) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM outer_runs WHERE started_at>=?`, formatTime(t)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count outer runs: %w", err)
	}
	return n, nil
}

func (s *Store) FailInterruptedRuns(ctx context.Context) (int, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `UPDATE outer_runs SET status='failed',payload_json=json_set(payload_json,'$.status','failed','$.error','stopped before it finished; it will run again on schedule','$.finished_at',?) WHERE status='running'`, now.Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("fail interrupted runs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count interrupted runs: %w", err)
	}
	return int(n), nil
}

// OuterGradeCostSince sums grading costs for one ingester after the fetch began.
func (s *Store) OuterGradeCostSince(ctx context.Context, ingester string, since time.Time) (float64, error) {
	var cost float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(json_extract(payload_json,'$.cost_usd'),0)),0) FROM outer_runs WHERE ingester=? AND kind='grade' AND started_at>=?`, ingester, formatTime(since)).Scan(&cost)
	if err != nil {
		return 0, fmt.Errorf("sum grading costs: %w", err)
	}
	return cost, nil
}
