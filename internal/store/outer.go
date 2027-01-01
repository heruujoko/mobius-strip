package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint failed")
}

func projectModeTx(ctx context.Context, tx *sql.Tx, projectID string) (domain.ProjectMode, bool, error) {
	if projectID == "" {
		return "", false, nil
	}
	var mode string
	err := tx.QueryRowContext(ctx, `SELECT mode FROM projects WHERE id = ?`, projectID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("check project mode: %w", err)
	}
	return domain.ProjectMode(mode), true, nil
}

func (s *Store) CreateProject(ctx context.Context, p domain.Project) (domain.Project, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return domain.Project{}, errors.New("project name must not be empty")
	}
	if p.Mode == "" {
		p.Mode = domain.ProjectModeInherit
	}
	if !p.Mode.Valid() {
		return domain.Project{}, fmt.Errorf("invalid project mode %q", p.Mode)
	}
	if p.ID == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return domain.Project{}, fmt.Errorf("generate project ID: %w", err)
		}
		p.ID = fmt.Sprintf("proj_%x", b)
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	} else {
		p.CreatedAt = p.CreatedAt.UTC()
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = p.CreatedAt
	} else {
		p.UpdatedAt = p.UpdatedAt.UTC()
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO projects (id, name, description, mode, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Description, string(p.Mode), formatTime(p.CreatedAt), formatTime(p.UpdatedAt),
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return domain.Project{}, ErrProjectExists
		}
		return domain.Project{}, fmt.Errorf("create project: %w", err)
	}
	return p, nil
}

func (s *Store) GetProject(ctx context.Context, id string) (domain.Project, error) {
	var (
		p                    domain.Project
		mode, created, updAt string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, description, mode, created_at, updated_at FROM projects WHERE id = ?`, id,
	).Scan(&p.ID, &p.Name, &p.Description, &mode, &created, &updAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Project{}, ErrNotFound
	}
	if err != nil {
		return domain.Project{}, fmt.Errorf("get project: %w", err)
	}
	p.Mode = domain.ProjectMode(mode)
	if p.CreatedAt, err = parseTime(created); err != nil {
		return domain.Project{}, fmt.Errorf("parse project created_at: %w", err)
	}
	if p.UpdatedAt, err = parseTime(updAt); err != nil {
		return domain.Project{}, fmt.Errorf("parse project updated_at: %w", err)
	}
	return p, nil
}

func (s *Store) ListProjects(ctx context.Context) ([]domain.Project, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, description, mode, created_at, updated_at FROM projects ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()

	var out []domain.Project
	for rows.Next() {
		var (
			p                    domain.Project
			mode, created, updAt string
		)
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &mode, &created, &updAt); err != nil {
			return nil, fmt.Errorf("scan project: %w", err)
		}
		p.Mode = domain.ProjectMode(mode)
		if p.CreatedAt, err = parseTime(created); err != nil {
			return nil, fmt.Errorf("parse project created_at: %w", err)
		}
		if p.UpdatedAt, err = parseTime(updAt); err != nil {
			return nil, fmt.Errorf("parse project updated_at: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate projects: %w", err)
	}
	return out, nil
}

func (s *Store) UpdateProject(ctx context.Context, id string, name, description *string, mode *domain.ProjectMode) (domain.Project, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Project{}, fmt.Errorf("begin project update: %w", err)
	}
	defer tx.Rollback()

	var (
		p                    domain.Project
		modeStr, created, up string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT id, name, description, mode, created_at, updated_at FROM projects WHERE id = ?`, id,
	).Scan(&p.ID, &p.Name, &p.Description, &modeStr, &created, &up)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Project{}, ErrNotFound
	}
	if err != nil {
		return domain.Project{}, fmt.Errorf("find project to update: %w", err)
	}
	p.Mode = domain.ProjectMode(modeStr)
	if p.CreatedAt, err = parseTime(created); err != nil {
		return domain.Project{}, fmt.Errorf("parse project created_at: %w", err)
	}

	if name != nil {
		trimmed := strings.TrimSpace(*name)
		if trimmed == "" {
			return domain.Project{}, errors.New("project name must not be empty")
		}
		p.Name = trimmed
	}
	if description != nil {
		p.Description = *description
	}
	if mode != nil {
		if !mode.Valid() {
			return domain.Project{}, fmt.Errorf("invalid project mode %q", *mode)
		}
		p.Mode = *mode
	}
	p.UpdatedAt = time.Now().UTC()

	if _, err := tx.ExecContext(ctx,
		`UPDATE projects SET name = ?, description = ?, mode = ?, updated_at = ? WHERE id = ?`,
		p.Name, p.Description, string(p.Mode), formatTime(p.UpdatedAt), p.ID,
	); err != nil {
		if isUniqueConstraintErr(err) {
			return domain.Project{}, ErrProjectExists
		}
		return domain.Project{}, fmt.Errorf("update project: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.Project{}, fmt.Errorf("commit project update: %w", err)
	}
	return p, nil
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin project delete: %w", err)
	}
	defer tx.Rollback()

	var existingID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE id = ?`, id).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("find project to delete: %w", err)
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT id, payload_json FROM signals WHERE json_extract(payload_json, '$.project_id') = ?`, id,
	)
	if err != nil {
		return fmt.Errorf("list project cards: %w", err)
	}
	type sigRow struct {
		id  string
		raw string
	}
	var cards []sigRow
	for rows.Next() {
		var r sigRow
		if err := rows.Scan(&r.id, &r.raw); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan project card: %w", err)
		}
		cards = append(cards, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate project cards: %w", err)
	}
	_ = rows.Close()

	for _, r := range cards {
		var sig domain.SignalIn
		if err := json.Unmarshal([]byte(r.raw), &sig); err != nil {
			return fmt.Errorf("decode project card: %w", err)
		}
		sig.ProjectID = ""
		sig.ProjectManual = false
		data, err := json.Marshal(sig)
		if err != nil {
			return fmt.Errorf("encode unassigned card: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE signals SET payload_json = ? WHERE id = ?`, string(data), r.id); err != nil {
			return fmt.Errorf("unassign card: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete project: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit project delete: %w", err)
	}
	return nil
}

func (s *Store) AssignCardProject(ctx context.Context, cardID, projectID string, manual bool) (domain.SignalIn, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SignalIn{}, fmt.Errorf("begin assign card project: %w", err)
	}
	defer tx.Rollback()

	var raw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE id = ?`, cardID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SignalIn{}, ErrNotFound
	}
	if err != nil {
		return domain.SignalIn{}, fmt.Errorf("find card to assign: %w", err)
	}
	var p domain.SignalIn
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return domain.SignalIn{}, fmt.Errorf("decode card to assign: %w", err)
	}
	if p.Status == domain.SignalClosed || p.Ingester == "" {
		return domain.SignalIn{}, ErrNotFound
	}

	if p.ProjectID != "" {
		curMode, exists, err := projectModeTx(ctx, tx, p.ProjectID)
		if err != nil {
			return domain.SignalIn{}, err
		}
		if exists && curMode == domain.ProjectModeFreeze {
			return domain.SignalIn{}, ErrProjectFrozen
		}
	}
	if projectID != "" {
		targetMode, exists, err := projectModeTx(ctx, tx, projectID)
		if err != nil {
			return domain.SignalIn{}, err
		}
		if !exists {
			return domain.SignalIn{}, ErrNotFound
		}
		if targetMode == domain.ProjectModeFreeze {
			return domain.SignalIn{}, ErrProjectFrozen
		}
	}

	p.ProjectID = projectID
	p.ProjectManual = manual
	data, err := json.Marshal(p)
	if err != nil {
		return domain.SignalIn{}, fmt.Errorf("encode assigned card: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE signals SET payload_json = ? WHERE id = ?`, string(data), p.ID); err != nil {
		return domain.SignalIn{}, fmt.Errorf("save card project: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.SignalIn{}, fmt.Errorf("commit card project: %w", err)
	}
	return p, nil
}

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
		if old.Status != domain.SignalClosed && old.ProjectID != "" {
			mode, exists, modeErr := projectModeTx(ctx, tx, old.ProjectID)
			if modeErr != nil {
				return domain.SignalIn{}, "", modeErr
			}
			if exists && mode == domain.ProjectModeFreeze {
				return old, "unchanged", nil
			}
		}
		if old.Revision == p.Revision && old.Status != domain.SignalClosed {
			return old, "unchanged", nil
		}
		outcome = "changed"
		p.ID = old.ID
		p.ReceivedAt = old.ReceivedAt
		if old.Status == domain.SignalClosed && old.ProjectID != "" {
			mode, exists, modeErr := projectModeTx(ctx, tx, old.ProjectID)
			if modeErr != nil {
				return domain.SignalIn{}, "", modeErr
			}
			if exists && mode != domain.ProjectModeFreeze {
				p.ProjectID = old.ProjectID
				p.ProjectManual = old.ProjectManual
			}
		} else {
			p.ProjectID = old.ProjectID
			p.ProjectManual = old.ProjectManual
		}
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
		if p.ProjectID != "" {
			mode, exists, modeErr := projectModeTx(ctx, tx, p.ProjectID)
			if modeErr != nil {
				return 0, modeErr
			}
			if exists && mode == domain.ProjectModeFreeze {
				continue
			}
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
	return s.SetGradeAndProject(ctx, id, revision, g, reason, "", false)
}

func (s *Store) SetGradeAndProject(ctx context.Context, id, revision string, g domain.Grade, reason string, projectID string, applyProject bool) (bool, error) {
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
	if p.ProjectID != "" {
		curMode, exists, modeErr := projectModeTx(ctx, tx, p.ProjectID)
		if modeErr != nil {
			return false, modeErr
		}
		if exists && curMode == domain.ProjectModeFreeze {
			return false, nil
		}
	}
	p.Grade = g
	p.GradeReason = reason
	if applyProject && !p.ProjectManual {
		if projectID == "" {
			p.ProjectID = ""
		} else {
			targetMode, exists, modeErr := projectModeTx(ctx, tx, projectID)
			if modeErr != nil {
				return false, modeErr
			}
			if exists && targetMode != domain.ProjectModeFreeze {
				p.ProjectID = projectID
			}
		}
	}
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

func (s *Store) ApplyRepopulateAssignments(ctx context.Context, assignments map[string]string) (int, error) {
	if len(assignments) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin repopulate assignments: %w", err)
	}
	defer tx.Rollback()

	modes := map[string]domain.ProjectMode{}
	rows, err := tx.QueryContext(ctx, `SELECT id, mode FROM projects`)
	if err != nil {
		return 0, fmt.Errorf("list project modes: %w", err)
	}
	for rows.Next() {
		var id, mode string
		if err := rows.Scan(&id, &mode); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan project mode: %w", err)
		}
		modes[id] = domain.ProjectMode(mode)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate project modes: %w", err)
	}
	_ = rows.Close()

	moved := 0
	for cardID, targetID := range assignments {
		if targetID != "" {
			mode, exists := modes[targetID]
			if !exists || mode == domain.ProjectModeFreeze {
				continue
			}
		}
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT payload_json FROM signals WHERE id = ?`, cardID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("find card for repopulate: %w", err)
		}
		var p domain.SignalIn
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return 0, fmt.Errorf("decode card for repopulate: %w", err)
		}
		if p.Status == domain.SignalClosed || p.Ingester == "" || p.ProjectManual {
			continue
		}
		if p.ProjectID != "" {
			if curMode, exists := modes[p.ProjectID]; exists && curMode == domain.ProjectModeFreeze {
				continue
			}
		}
		if p.ProjectID == targetID {
			continue
		}
		p.ProjectID = targetID
		data, err := json.Marshal(p)
		if err != nil {
			return 0, fmt.Errorf("encode repopulated card: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE signals SET payload_json = ? WHERE id = ?`, string(data), p.ID); err != nil {
			return 0, fmt.Errorf("save repopulated card: %w", err)
		}
		moved++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit repopulate assignments: %w", err)
	}
	return moved, nil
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
