/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package postgres is the apps store on Postgres, through lib/pq and
// database/sql.
//
// The schema is one embedded file applied on Open under an advisory lock, so
// replicas starting together do not race.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	// The driver database/sql opens "postgres" with.
	_ "github.com/lib/pq"

	"github.com/railgrid/railgrid/pkg/addons/apps/store"
)

//go:embed schema.sql
var schema string

// schemaLock is the advisory lock key the schema is applied under.
const schemaLock = 5502918372651094473

// Store is the Postgres store.
type Store struct {
	db *sql.DB
}

var _ store.Store = &Store{}

// Open connects and applies the schema.
func Open(ctx context.Context, dsn string) (*Store, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, fmt.Errorf("%w: postgres dsn is required", store.ErrInvalid)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetMaxIdleConns(2)
	db.SetMaxOpenConns(8)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if err := applySchema(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func applySchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("apply apps schema: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(schemaLock)); err != nil {
		return fmt.Errorf("lock apps schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply apps schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("apply apps schema: %w", err)
	}
	return nil
}

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

// GetProjectThumbnailMetadata implements store.Store.
func (s *Store) GetProjectThumbnailMetadata(ctx context.Context, scope store.Scope) (store.ProjectThumbnailMetadata, error) {
	if err := scope.Validate(); err != nil {
		return store.ProjectThumbnailMetadata{}, err
	}
	var out store.ProjectThumbnailMetadata
	var revision int64
	err := s.db.QueryRowContext(ctx, `
		SELECT preview_revision, variant, content_type, sha256, captured_at
		FROM apps_project_thumbnails
		WHERE cluster = $1 AND project_name = $2 AND project_uid = $3`,
		scope.Cluster, scope.ProjectName, scope.ProjectUID,
	).Scan(&revision, &out.Variant, &out.ContentType, &out.SHA256, &out.CapturedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ProjectThumbnailMetadata{}, store.ErrNotFound
	}
	if err != nil {
		return store.ProjectThumbnailMetadata{}, fmt.Errorf("get project thumbnail metadata: %w", err)
	}
	out.PreviewRevision = uint64(revision)
	out.CapturedAt = out.CapturedAt.UTC()
	return out, nil
}

// GetProjectThumbnail implements store.Store.
func (s *Store) GetProjectThumbnail(ctx context.Context, scope store.Scope) (store.ProjectThumbnail, error) {
	if err := scope.Validate(); err != nil {
		return store.ProjectThumbnail{}, err
	}
	var out store.ProjectThumbnail
	var revision int64
	err := s.db.QueryRowContext(ctx, `
		SELECT preview_revision, variant, content_type, sha256, image, captured_at
		FROM apps_project_thumbnails
		WHERE cluster = $1 AND project_name = $2 AND project_uid = $3`,
		scope.Cluster, scope.ProjectName, scope.ProjectUID,
	).Scan(&revision, &out.Variant, &out.ContentType, &out.SHA256, &out.Data, &out.CapturedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ProjectThumbnail{}, store.ErrNotFound
	}
	if err != nil {
		return store.ProjectThumbnail{}, fmt.Errorf("get project thumbnail: %w", err)
	}
	out.PreviewRevision = uint64(revision)
	out.CapturedAt = out.CapturedAt.UTC()
	return out, nil
}

// PutProjectThumbnail implements store.Store. The upsert's WHERE keeps a
// later revision against a slower writer, in one statement, so two replicas
// capturing at once agree.
func (s *Store) PutProjectThumbnail(ctx context.Context, scope store.Scope, thumbnail store.ProjectThumbnail) error {
	if err := store.ValidateThumbnail(scope, thumbnail); err != nil {
		return err
	}
	if thumbnail.PreviewRevision > 1<<63-1 {
		return fmt.Errorf("%w: preview revision %d is out of range", store.ErrInvalid, thumbnail.PreviewRevision)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO apps_project_thumbnails (
			cluster, project_name, project_uid, preview_revision, variant, content_type, sha256, image, captured_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (cluster, project_name, project_uid) DO UPDATE SET
			preview_revision = EXCLUDED.preview_revision, variant = EXCLUDED.variant,
			content_type = EXCLUDED.content_type, sha256 = EXCLUDED.sha256,
			image = EXCLUDED.image, captured_at = EXCLUDED.captured_at
		WHERE apps_project_thumbnails.preview_revision <= EXCLUDED.preview_revision`,
		scope.Cluster, scope.ProjectName, scope.ProjectUID, int64(thumbnail.PreviewRevision),
		thumbnail.Variant, thumbnail.ContentType, thumbnail.SHA256, thumbnail.Data, thumbnail.CapturedAt.UTC())
	if err != nil {
		return fmt.Errorf("put project thumbnail: %w", err)
	}
	return nil
}

// DeleteProject implements store.Store.
func (s *Store) DeleteProject(ctx context.Context, scope store.Scope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `
		DELETE FROM apps_project_thumbnails
		WHERE cluster = $1 AND project_name = $2 AND project_uid = $3`,
		scope.Cluster, scope.ProjectName, scope.ProjectUID); err != nil {
		return fmt.Errorf("delete project rows: %w", err)
	}
	return nil
}
