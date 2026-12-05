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

// Package postgres is the agents store on Postgres, through lib/pq and
// database/sql, the same way as the assistant store: one embedded schema
// applied on Open under an advisory lock, so replicas starting together do
// not race.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

//go:embed schema.sql
var schema string

// schemaLock is the advisory lock key the schema is applied under; not the
// assistant store's.
const schemaLock = 7428091361029384757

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
	db.SetMaxIdleConns(4)
	db.SetMaxOpenConns(16)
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
		return fmt.Errorf("apply agents schema: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(schemaLock)); err != nil {
		return fmt.Errorf("lock agents schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply agents schema: %w", err)
	}
	return tx.Commit()
}

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

func invalid(what string) error { return fmt.Errorf("%w: %s required", store.ErrInvalid, what) }

func (s *Store) PutMemory(ctx context.Context, cluster, agentUID string, m store.Memory) (store.Memory, error) {
	if cluster == "" || agentUID == "" || strings.TrimSpace(m.Body) == "" {
		return store.Memory{}, invalid("cluster, agent uid and body")
	}
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO agents_memories (cluster, agent_uid, id, title, body, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, now(), now())
		ON CONFLICT (cluster, agent_uid, id) DO UPDATE SET title = EXCLUDED.title, body = EXCLUDED.body, updated_at = now()
		RETURNING created_at, updated_at`,
		cluster, agentUID, m.ID, m.Title, m.Body).Scan(&m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return store.Memory{}, fmt.Errorf("put memory: %w", err)
	}
	return m, nil
}

func (s *Store) ListMemories(ctx context.Context, cluster, agentUID string, limit int) ([]store.Memory, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, body, created_at, updated_at FROM agents_memories
		WHERE cluster = $1 AND agent_uid = $2 ORDER BY updated_at DESC, id LIMIT $3`,
		cluster, agentUID, store.ClampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list memories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []store.Memory{}
	for rows.Next() {
		var m store.Memory
		if err := rows.Scan(&m.ID, &m.Title, &m.Body, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMemory(ctx context.Context, cluster, agentUID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM agents_memories WHERE cluster = $1 AND agent_uid = $2 AND id = $3`, cluster, agentUID, id)
	if err != nil {
		return fmt.Errorf("delete memory: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) RecordWebhookDelivery(ctx context.Context, cluster string, d store.WebhookDelivery, retain int) error {
	if cluster == "" || d.WebhookUID == "" || d.ID == "" {
		return invalid("cluster, webhook uid and id")
	}
	if retain <= 0 {
		return nil
	}
	headers, err := json.Marshal(d.Headers)
	if err != nil {
		return err
	}
	routes := d.Routes
	if routes == nil {
		routes = []store.WebhookRoute{}
	}
	routesJSON, err := json.Marshal(routes)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agents_webhook_deliveries (cluster, webhook_uid, id, webhook_name, delivery_id, received_at, outcome, reason,
			event_type, action, repository, content_type, headers, body, body_truncated, replay_of, routes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		cluster, d.WebhookUID, d.ID, d.WebhookName, d.DeliveryID, d.ReceivedAt.UTC(), d.Outcome, d.Reason,
		d.EventType, d.Action, d.Repository, d.ContentType, headers, d.Body, d.BodyTruncated, d.ReplayOf, routesJSON); err != nil {
		return fmt.Errorf("record delivery: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM agents_webhook_deliveries WHERE cluster = $1 AND webhook_uid = $2 AND seq < (
			SELECT min(seq) FROM (SELECT seq FROM agents_webhook_deliveries
				WHERE cluster = $1 AND webhook_uid = $2 ORDER BY seq DESC LIMIT $3) newest)`,
		cluster, d.WebhookUID, retain); err != nil {
		return fmt.Errorf("prune deliveries: %w", err)
	}
	return tx.Commit()
}

const deliveryColumns = `id, webhook_name, webhook_uid, delivery_id, received_at, outcome, reason, event_type, action,
	repository, content_type, headers, body, body_truncated, replay_of, routes`

func scanDelivery(row interface{ Scan(...any) error }) (store.WebhookDelivery, error) {
	var d store.WebhookDelivery
	var headers, routes []byte
	if err := row.Scan(&d.ID, &d.WebhookName, &d.WebhookUID, &d.DeliveryID, &d.ReceivedAt, &d.Outcome, &d.Reason,
		&d.EventType, &d.Action, &d.Repository, &d.ContentType, &headers, &d.Body, &d.BodyTruncated, &d.ReplayOf, &routes); err != nil {
		return d, err
	}
	if len(headers) > 0 && string(headers) != "null" {
		if err := json.Unmarshal(headers, &d.Headers); err != nil {
			return d, err
		}
	}
	if err := json.Unmarshal(routes, &d.Routes); err != nil {
		return d, err
	}
	d.BodySize = len(d.Body)
	return d, nil
}

func (s *Store) ListWebhookDeliveries(ctx context.Context, cluster, webhookUID string, q store.WebhookDeliveryQuery) ([]store.WebhookDelivery, error) {
	where := []string{"cluster = $1", "webhook_uid = $2"}
	args := []any{cluster, webhookUID}
	if q.Outcome != "" {
		args = append(args, q.Outcome)
		where = append(where, fmt.Sprintf("outcome = $%d", len(args)))
	}
	if q.DeliveryID != "" {
		args = append(args, q.DeliveryID)
		where = append(where, fmt.Sprintf("delivery_id = $%d", len(args)))
	}
	if q.Trigger != "" {
		raw, _ := json.Marshal([]map[string]string{{"trigger": q.Trigger}})
		args = append(args, string(raw))
		where = append(where, fmt.Sprintf("routes @> $%d::jsonb", len(args)))
	}
	args = append(args, store.ClampLimit(q.Limit))
	rows, err := s.db.QueryContext(ctx, `SELECT `+deliveryColumns+` FROM agents_webhook_deliveries WHERE `+
		strings.Join(where, " AND ")+fmt.Sprintf(` ORDER BY seq DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []store.WebhookDelivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, store.Preview(d))
	}
	return out, rows.Err()
}

func (s *Store) GetWebhookDelivery(ctx context.Context, cluster, webhookUID, id string) (store.WebhookDelivery, bool, error) {
	d, err := scanDelivery(s.db.QueryRowContext(ctx, `SELECT `+deliveryColumns+` FROM agents_webhook_deliveries
		WHERE cluster = $1 AND webhook_uid = $2 AND id = $3`, cluster, webhookUID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return store.WebhookDelivery{}, false, nil
	}
	if err != nil {
		return store.WebhookDelivery{}, false, fmt.Errorf("get delivery: %w", err)
	}
	return d, true, nil
}

func (s *Store) PurgeWebhookDeliveries(ctx context.Context, cluster, webhookUID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_webhook_deliveries WHERE cluster = $1 AND webhook_uid = $2`, cluster, webhookUID)
	return err
}

func (s *Store) PutRunInput(ctx context.Context, cluster, run, input string) error {
	if cluster == "" || run == "" {
		return invalid("cluster and run")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agents_run_inputs (cluster, run, input) VALUES ($1, $2, $3)
		ON CONFLICT (cluster, run) DO UPDATE SET input = EXCLUDED.input, created_at = now()`, cluster, run, input)
	return err
}

func (s *Store) GetRunInput(ctx context.Context, cluster, run string) (string, bool, error) {
	var input string
	err := s.db.QueryRowContext(ctx, `SELECT input FROM agents_run_inputs WHERE cluster = $1 AND run = $2`, cluster, run).Scan(&input)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return input, err == nil, err
}

func (s *Store) PutRunOptions(ctx context.Context, cluster, run string, opts store.RunOptions) error {
	if cluster == "" || run == "" {
		return invalid("cluster and run")
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO agents_run_options (cluster, run, options) VALUES ($1, $2, $3)
		ON CONFLICT (cluster, run) DO UPDATE SET options = EXCLUDED.options, created_at = now()`, cluster, run, string(raw))
	return err
}

func (s *Store) GetRunOptions(ctx context.Context, cluster, run string) (store.RunOptions, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT options FROM agents_run_options WHERE cluster = $1 AND run = $2`, cluster, run).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return store.RunOptions{}, false, nil
	}
	if err != nil {
		return store.RunOptions{}, false, err
	}
	var opts store.RunOptions
	if err := json.Unmarshal([]byte(raw), &opts); err != nil {
		return store.RunOptions{}, false, fmt.Errorf("run %s options: %w", run, err)
	}
	return opts, true, nil
}

func (s *Store) DeleteRunOptions(ctx context.Context, cluster, run string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_run_options WHERE cluster = $1 AND run = $2`, cluster, run)
	return err
}

func (s *Store) DeleteRunInput(ctx context.Context, cluster, run string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_run_inputs WHERE cluster = $1 AND run = $2`, cluster, run)
	return err
}

func (s *Store) ChannelSession(ctx context.Context, cluster, channel, chat string) (string, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT session_id FROM agents_channel_sessions WHERE cluster = $1 AND channel = $2 AND chat = $3`,
		cluster, channel, chat).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (s *Store) SetChannelSession(ctx context.Context, cluster, channel, chat, sessionID string) error {
	if cluster == "" || channel == "" || chat == "" || sessionID == "" {
		return invalid("cluster, channel, chat and session")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agents_channel_sessions (cluster, channel, chat, session_id) VALUES ($1, $2, $3, $4)
		ON CONFLICT (cluster, channel, chat) DO UPDATE SET session_id = EXCLUDED.session_id, updated_at = now()`,
		cluster, channel, chat, sessionID)
	return err
}

func (s *Store) FirstInbound(ctx context.Context, cluster, channel, id string) (bool, error) {
	if cluster == "" || channel == "" || id == "" {
		return false, invalid("cluster, channel and id")
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO agents_channel_inbound (cluster, channel, id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, cluster, channel, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
