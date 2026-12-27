package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// JobTimingRecord represents a cached structured job timing breakdown (no raw logs).
type JobTimingRecord struct {
	ProjectID       int64
	PipelineID      int64
	JobID           int64
	ParserVersion   int
	Status          string
	QueuedSeconds   float64
	DurationSeconds float64
	SectionsJSON    []byte
	CreatedAt       int64
	FinishedAt      *int64
	CachedAt        int64
}

// GetPipelineJobTimings loads cached timing records for a pipeline matching minParserVersion.
func (s *Store) GetPipelineJobTimings(ctx context.Context, projectID, pipelineID int64, minParserVersion int) (map[int64]JobTimingRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT project_id, pipeline_id, job_id, parser_version, status,
		       queued_seconds, duration_seconds, sections_json,
		       created_at, finished_at, cached_at
		FROM job_timings
		WHERE project_id = ? AND pipeline_id = ? AND parser_version >= ?
	`, projectID, pipelineID, minParserVersion)
	if err != nil {
		return nil, fmt.Errorf("query pipeline job timings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := make(map[int64]JobTimingRecord)
	for rows.Next() {
		var r JobTimingRecord
		var finished sql.NullInt64
		if err := rows.Scan(
			&r.ProjectID,
			&r.PipelineID,
			&r.JobID,
			&r.ParserVersion,
			&r.Status,
			&r.QueuedSeconds,
			&r.DurationSeconds,
			&r.SectionsJSON,
			&r.CreatedAt,
			&finished,
			&r.CachedAt,
		); err != nil {
			return nil, fmt.Errorf("scan job timing: %w", err)
		}
		if finished.Valid {
			v := finished.Int64
			r.FinishedAt = &v
		}
		result[r.JobID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate job timings: %w", err)
	}
	return result, nil
}

// UpsertJobTiming inserts or updates a cached job timing breakdown.
func (s *Store) UpsertJobTiming(ctx context.Context, rec JobTimingRecord) error {
	if rec.CachedAt == 0 {
		rec.CachedAt = time.Now().Unix()
	}
	var finished any
	if rec.FinishedAt != nil {
		finished = *rec.FinishedAt
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO job_timings (
			project_id, pipeline_id, job_id, parser_version, status,
			queued_seconds, duration_seconds, sections_json,
			created_at, finished_at, cached_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, job_id) DO UPDATE SET
			pipeline_id = excluded.pipeline_id,
			parser_version = excluded.parser_version,
			status = excluded.status,
			queued_seconds = excluded.queued_seconds,
			duration_seconds = excluded.duration_seconds,
			sections_json = excluded.sections_json,
			created_at = excluded.created_at,
			finished_at = excluded.finished_at,
			cached_at = excluded.cached_at
	`,
		rec.ProjectID,
		rec.PipelineID,
		rec.JobID,
		rec.ParserVersion,
		rec.Status,
		rec.QueuedSeconds,
		rec.DurationSeconds,
		rec.SectionsJSON,
		rec.CreatedAt,
		finished,
		rec.CachedAt,
	)
	if err != nil {
		return fmt.Errorf("upsert job timing: %w", err)
	}
	return nil
}
