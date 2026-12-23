package store

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
)

const (
	StatusQueued       = "queued"
	StatusSynthesizing = "synthesizing"
	StatusReady        = "ready"
	StatusPlaying      = "playing"
	StatusPlayed       = "played"
	StatusFailed       = "failed"
)

type Job struct {
	ID            string  `json:"id"`
	APIKeyID      *string `json:"api_key_id,omitempty"`
	SourceLabel   string  `json:"source_label"`
	Text          string  `json:"text"`
	Model         string  `json:"model"`
	Voice         string  `json:"voice"`
	AutoPlay      bool    `json:"auto_play"`
	Status        string  `json:"status"`
	AudioPath     string  `json:"audio_path,omitempty"`
	DurationMs    int64   `json:"duration_ms"`
	ErrorMessage  string  `json:"error_message,omitempty"`
	CreatedAt     string  `json:"created_at"`
	SynthesizedAt *string `json:"synthesized_at,omitempty"`
	PlayedAt      *string `json:"played_at,omitempty"`
}

type JobFilter struct {
	Query  string
	Status string
	Limit  int
	Offset int
}

func (s *Store) CreateJob(j *Job) error {
	if j.ID == "" {
		j.ID = NewID()
	}
	if j.CreatedAt == "" {
		j.CreatedAt = nowRFC3339()
	}
	if j.Status == "" {
		j.Status = StatusQueued
	}
	autoPlayInt := 0
	if j.AutoPlay {
		autoPlayInt = 1
	}

	_, err := s.db.Exec(
		`INSERT INTO jobs (id, api_key_id, source_label, text, model, voice, auto_play, status, audio_path, duration_ms, error_message, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.APIKeyID, j.SourceLabel, j.Text, j.Model, j.Voice, autoPlayInt, j.Status, j.AudioPath, j.DurationMs, j.ErrorMessage, j.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert job: %w", err)
	}
	return nil
}

func (s *Store) GetJob(id string) (*Job, error) {
	row := s.db.QueryRow(
		`SELECT id, api_key_id, source_label, text, model, voice, auto_play, status, audio_path, duration_ms, error_message, created_at, synthesized_at, played_at
		 FROM jobs WHERE id = ?`,
		id,
	)
	return scanJob(row)
}

func (s *Store) ListJobs(f JobFilter) ([]Job, int, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	var conds []string
	var args []any

	if q := strings.TrimSpace(f.Query); q != "" {
		conds = append(conds, `(text LIKE ? ESCAPE '\' OR source_label LIKE ? ESCAPE '\')`)
		like := "%" + escapeLike(q) + "%"
		args = append(args, like, like)
	}
	if st := strings.TrimSpace(f.Status); st != "" && st != "all" {
		conds = append(conds, `status = ?`)
		args = append(args, st)
	}

	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM jobs "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count jobs: %w", err)
	}

	query := fmt.Sprintf(
		`SELECT id, api_key_id, source_label, text, model, voice, auto_play, status, audio_path, duration_ms, error_message, created_at, synthesized_at, played_at
		 FROM jobs %s ORDER BY created_at DESC LIMIT ? OFFSET ?`,
		where,
	)
	listArgs := append(append([]any{}, args...), f.Limit, f.Offset)
	rows, err := s.db.Query(query, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list jobs: %w", err)
	}
	defer rows.Close()

	jobs := make([]Job, 0)
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		jobs = append(jobs, *j)
	}
	return jobs, total, rows.Err()
}

func (s *Store) UpdateJobStatus(id, status, errMsg string) error {
	_, err := s.db.Exec(
		`UPDATE jobs SET status = ?, error_message = ? WHERE id = ?`,
		status, errMsg, id,
	)
	return err
}

func (s *Store) MarkJobSynthesized(id, audioPath string, durationMs int64) error {
	now := nowRFC3339()
	res, err := s.db.Exec(
		`UPDATE jobs SET status = ?, audio_path = ?, duration_ms = ?, error_message = '', synthesized_at = ? WHERE id = ?`,
		StatusReady, audioPath, durationMs, now, id,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) MarkJobPlaying(id string) error {
	_, err := s.db.Exec(`UPDATE jobs SET status = ? WHERE id = ?`, StatusPlaying, id)
	return err
}

func (s *Store) MarkJobPlayed(id string) error {
	now := nowRFC3339()
	_, err := s.db.Exec(`UPDATE jobs SET status = ?, played_at = ? WHERE id = ?`, StatusPlayed, now, id)
	return err
}

func (s *Store) DeleteJob(id string) error {
	j, err := s.GetJob(id)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM jobs WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete job: %w", err)
	}
	if j.AudioPath != "" {
		if full, err := s.SafeResolveAudioPath(j.AudioPath); err == nil {
			_ = os.Remove(full)
		}
	}
	return nil
}

// PruneOldJobs deletes jobs beyond maxHistory count (keeping the most recent ones).
func (s *Store) PruneOldJobs(maxHistory int) (int, error) {
	if maxHistory <= 0 {
		return 0, nil
	}
	rows, err := s.db.Query(
		`SELECT id, audio_path FROM jobs
		 WHERE status NOT IN ('queued', 'synthesizing', 'playing')
		 ORDER BY created_at DESC LIMIT -1 OFFSET ?`,
		maxHistory,
	)
	if err != nil {
		return 0, err
	}
	type victim struct {
		id        string
		audioPath string
	}
	var victims []victim
	for rows.Next() {
		var v victim
		if err := rows.Scan(&v.id, &v.audioPath); err != nil {
			rows.Close()
			return 0, err
		}
		victims = append(victims, v)
	}
	rows.Close()

	deleted := 0
	for _, v := range victims {
		if _, err := s.db.Exec(`DELETE FROM jobs WHERE id = ?`, v.id); err == nil {
			if v.audioPath != "" {
				if full, err := s.SafeResolveAudioPath(v.audioPath); err == nil {
					_ = os.Remove(full)
				}
			}
			deleted++
		}
	}
	return deleted, nil
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(r rowScanner) (*Job, error) {
	var j Job
	var apiKeyID, synthAt, playedAt sql.NullString
	var autoPlayInt int

	err := r.Scan(
		&j.ID, &apiKeyID, &j.SourceLabel, &j.Text, &j.Model, &j.Voice,
		&autoPlayInt, &j.Status, &j.AudioPath, &j.DurationMs, &j.ErrorMessage,
		&j.CreatedAt, &synthAt, &playedAt,
	)
	if err != nil {
		return nil, err
	}
	j.AutoPlay = autoPlayInt != 0
	if apiKeyID.Valid {
		v := apiKeyID.String
		j.APIKeyID = &v
	}
	if synthAt.Valid {
		v := synthAt.String
		j.SynthesizedAt = &v
	}
	if playedAt.Valid {
		v := playedAt.String
		j.PlayedAt = &v
	}
	return &j, nil
}
