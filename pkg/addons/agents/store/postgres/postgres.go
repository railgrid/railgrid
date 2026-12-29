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
// not race. Webhook deliveries are announced across replicas with
// LISTEN/NOTIFY, as the assistant store's journal is.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/feed"
)

//go:embed schema.sql
var schema string

// schemaLock is the advisory lock key the schema is applied under; not the
// assistant store's.
const schemaLock = 7428091361029384757

// DeliveriesNotifyChannel is the LISTEN/NOTIFY channel a recorded or
// settled webhook delivery is announced on; the payload is a deliveryNotice.
const DeliveriesNotifyChannel = "agents_webhook_deliveries"

// Store is the Postgres store.
type Store struct {
	db *sql.DB
	// dsn is kept for the LISTEN connection, which must not be pooled.
	dsn string

	notices    feed.Feed[store.WebhookDeliveryNotice]
	listenOnce sync.Once
	listener   *pq.Listener
	closed     chan struct{}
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
	return &Store{db: db, dsn: dsn, closed: make(chan struct{}),
		notices: feed.Feed[store.WebhookDeliveryNotice]{Resync: store.WebhookDeliveryNotice{Resync: true}}}, nil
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

// Close closes the listener and the pool.
func (s *Store) Close() error {
	select {
	case <-s.closed:
		return nil
	default:
	}
	close(s.closed)
	// Taking the once makes a Watch racing with Close either finish starting
	// the listener before it is read here, or never start one.
	s.listenOnce.Do(func() {})
	if s.listener != nil {
		_ = s.listener.Close()
	}
	return s.db.Close()
}

func invalid(what string) error { return fmt.Errorf("%w: %s required", store.ErrInvalid, what) }

func (s *Store) PutMemory(ctx context.Context, cluster, agentUID string, m store.Memory) (store.Memory, error) {
	if cluster == "" || agentUID == "" || strings.TrimSpace(m.Body) == "" {
		return store.Memory{}, invalid("cluster, agent uid and body")
	}
	m.OwnerUser = strings.TrimSpace(m.OwnerUser)
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO agents_memories (cluster, agent_uid, id, owner_user, title, body, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now(), now())
		ON CONFLICT (cluster, agent_uid, id) DO UPDATE
		SET title = EXCLUDED.title, body = EXCLUDED.body, updated_at = now()
		WHERE agents_memories.owner_user = EXCLUDED.owner_user
		RETURNING created_at, updated_at`,
		cluster, agentUID, m.ID, m.OwnerUser, m.Title, m.Body).Scan(&m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Memory{}, store.ErrNotFound
	}
	if err != nil {
		return store.Memory{}, fmt.Errorf("put memory: %w", err)
	}
	return m, nil
}

func (s *Store) ListMemories(ctx context.Context, cluster, agentUID string, q store.MemoryQuery) ([]store.Memory, error) {
	q.OwnerUser = strings.TrimSpace(q.OwnerUser)
	var (
		rows *sql.Rows
		err  error
	)
	limit := store.ClampLimit(q.Limit)
	switch {
	case q.OwnerUser == "":
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, owner_user, title, body, created_at, updated_at FROM agents_memories
			WHERE cluster = $1 AND agent_uid = $2 AND owner_user = ''
			ORDER BY updated_at DESC, id LIMIT $3`,
			cluster, agentUID, limit)
	case q.IncludeShared:
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, owner_user, title, body, created_at, updated_at FROM agents_memories
			WHERE cluster = $1 AND agent_uid = $2 AND owner_user IN ('', $3)
			ORDER BY updated_at DESC, id LIMIT $4`,
			cluster, agentUID, q.OwnerUser, limit)
	default:
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, owner_user, title, body, created_at, updated_at FROM agents_memories
			WHERE cluster = $1 AND agent_uid = $2 AND owner_user = $3
			ORDER BY updated_at DESC, id LIMIT $4`,
			cluster, agentUID, q.OwnerUser, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list memories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []store.Memory{}
	for rows.Next() {
		var m store.Memory
		if err := rows.Scan(&m.ID, &m.OwnerUser, &m.Title, &m.Body, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMemory(ctx context.Context, cluster, agentUID, ownerUser, id string) error {
	ownerUser = strings.TrimSpace(ownerUser)
	res, err := s.db.ExecContext(ctx, `DELETE FROM agents_memories WHERE cluster = $1 AND agent_uid = $2 AND owner_user = $3 AND id = $4`, cluster, agentUID, ownerUser, id)
	if err != nil {
		return fmt.Errorf("delete memory: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteMemories(ctx context.Context, cluster, agentUID string) error {
	if cluster == "" || agentUID == "" {
		return invalid("cluster and agent uid")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_memories WHERE cluster = $1 AND agent_uid = $2`, cluster, agentUID)
	return err
}

// deliveryNotice is the payload of a DeliveriesNotifyChannel notification.
type deliveryNotice struct {
	Cluster     string `json:"c"`
	WebhookName string `json:"n"`
	WebhookUID  string `json:"u"`
	ID          string `json:"i"`
	Pending     bool   `json:"p,omitempty"`
}

// notify announces a delivery inside tx: Postgres delivers it on commit,
// never before the row is readable.
func notify(ctx context.Context, tx *sql.Tx, n deliveryNotice) error {
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `SELECT pg_notify($1, $2)`, DeliveriesNotifyChannel, string(payload))
	return err
}

func (s *Store) RecordWebhookDelivery(ctx context.Context, cluster string, d store.WebhookDelivery) error {
	if cluster == "" || d.WebhookUID == "" || d.ID == "" {
		return invalid("cluster, webhook uid and id")
	}
	headers, err := json.Marshal(d.Headers)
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
			event_type, action, repository, content_type, headers, body, body_truncated, replay_of, replay_trigger, routes, pending)
		VALUES ($1, $2, $3, $4, $5, $6, $7, '', $8, $9, $10, $11, $12, $13, $14, $15, $16, '[]'::jsonb, true)`,
		cluster, d.WebhookUID, d.ID, d.WebhookName, d.DeliveryID, d.ReceivedAt.UTC(), store.OutcomePending,
		d.EventType, d.Action, d.Repository, d.ContentType, headers, d.Body, d.BodyTruncated, d.ReplayOf, d.ReplayTrigger); err != nil {
		return fmt.Errorf("record delivery: %w", err)
	}
	if err := notify(ctx, tx, deliveryNotice{Cluster: cluster, WebhookName: d.WebhookName, WebhookUID: d.WebhookUID, ID: d.ID, Pending: true}); err != nil {
		return fmt.Errorf("announce delivery: %w", err)
	}
	return tx.Commit()
}

func (s *Store) PendingWebhookDeliveries(ctx context.Context, cluster, webhookUID string, limit int) ([]store.WebhookDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deliveryColumns+` FROM agents_webhook_deliveries
		WHERE cluster = $1 AND webhook_uid = $2 AND pending ORDER BY seq LIMIT $3`, cluster, webhookUID, store.ClampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list pending deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []store.WebhookDelivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) SettleWebhookDelivery(ctx context.Context, cluster string, d store.WebhookDelivery, retain int) error {
	if cluster == "" || d.WebhookUID == "" || d.ID == "" {
		return invalid("cluster, webhook uid and id")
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
	var name string
	err = tx.QueryRowContext(ctx, `
		UPDATE agents_webhook_deliveries SET outcome = $4, reason = $5, routes = $6, body = $7, pending = false
		WHERE cluster = $1 AND webhook_uid = $2 AND id = $3
		RETURNING webhook_name`, cluster, d.WebhookUID, d.ID, d.Outcome, d.Reason, routesJSON, d.Body).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("settle delivery: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM agents_webhook_deliveries WHERE cluster = $1 AND webhook_uid = $2 AND NOT pending AND seq NOT IN (
			SELECT seq FROM agents_webhook_deliveries
			WHERE cluster = $1 AND webhook_uid = $2 AND NOT pending ORDER BY seq DESC LIMIT $3)`,
		cluster, d.WebhookUID, max(retain, 0)); err != nil {
		return fmt.Errorf("prune deliveries: %w", err)
	}
	if err := notify(ctx, tx, deliveryNotice{Cluster: cluster, WebhookName: name, WebhookUID: d.WebhookUID, ID: d.ID}); err != nil {
		return fmt.Errorf("announce delivery: %w", err)
	}
	return tx.Commit()
}

// WatchWebhookDeliveries subscribes over one process-wide LISTEN connection,
// opened on first use. lib/pq reconnects on its own; a reconnect is a Resync,
// since what was announced while it was down is gone.
func (s *Store) WatchWebhookDeliveries(context.Context) (<-chan store.WebhookDeliveryNotice, func(), error) {
	s.listenOnce.Do(s.startListener)
	ch, cancel := s.notices.Subscribe()
	return ch, cancel, nil
}

func (s *Store) startListener() {
	select {
	case <-s.closed:
		return
	default:
	}
	logger := klog.Background().WithName("agents-store")
	listener := pq.NewListener(s.dsn, 2*time.Second, time.Minute, func(event pq.ListenerEventType, err error) {
		if err != nil {
			logger.Error(err, "Delivery listener connection changed", "event", event)
		}
	})
	if err := listener.Listen(DeliveriesNotifyChannel); err != nil {
		logger.Error(err, "Delivery listener could not subscribe; it resyncs once it reconnects")
	}
	s.listener = listener
	go func() {
		for n := range listener.NotificationChannel() {
			var notice deliveryNotice
			if n == nil || json.Unmarshal([]byte(n.Extra), &notice) != nil {
				s.notices.PublishResync()
				continue
			}
			s.notices.Publish(store.WebhookDeliveryNotice{Cluster: notice.Cluster, WebhookName: notice.WebhookName,
				WebhookUID: notice.WebhookUID, ID: notice.ID, Pending: notice.Pending})
		}
	}()
}

const deliveryColumns = `id, webhook_name, webhook_uid, delivery_id, received_at, outcome, reason, event_type, action,
	repository, content_type, headers, body, body_truncated, replay_of, routes, pending, replay_trigger`

func scanDelivery(row interface{ Scan(...any) error }) (store.WebhookDelivery, error) {
	var d store.WebhookDelivery
	var headers, routes []byte
	if err := row.Scan(&d.ID, &d.WebhookName, &d.WebhookUID, &d.DeliveryID, &d.ReceivedAt, &d.Outcome, &d.Reason,
		&d.EventType, &d.Action, &d.Repository, &d.ContentType, &headers, &d.Body, &d.BodyTruncated, &d.ReplayOf, &routes, &d.Pending, &d.ReplayTrigger); err != nil {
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

func (s *Store) DeleteChannelSessions(ctx context.Context, cluster, channel string) error {
	if cluster == "" || channel == "" {
		return invalid("cluster and channel")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_channel_sessions WHERE cluster = $1 AND channel = $2`, cluster, channel)
	return err
}

func (s *Store) CommandHandled(ctx context.Context, cluster, channelUID, id string) (bool, error) {
	if cluster == "" || channelUID == "" || id == "" {
		return false, invalid("cluster, channel uid and id")
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM agents_channel_inbound WHERE cluster = $1 AND channel = $2 AND id = $3`,
		cluster, channelUID, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) MarkCommandHandled(ctx context.Context, cluster, channelUID, id string) error {
	if cluster == "" || channelUID == "" || id == "" {
		return invalid("cluster, channel uid and id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agents_channel_inbound (cluster, channel, id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, cluster, channelUID, id); err != nil {
		return fmt.Errorf("mark command: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM agents_channel_inbound WHERE cluster = $1 AND received_at < now() - $2::float8 * interval '1 second'`,
		cluster, store.CommandRetention.Seconds()); err != nil {
		return fmt.Errorf("prune command marks: %w", err)
	}
	return tx.Commit()
}

func (s *Store) DeleteCommandMarks(ctx context.Context, cluster, channelUID string) error {
	if cluster == "" || channelUID == "" {
		return invalid("cluster and channel uid")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_channel_inbound WHERE cluster = $1 AND channel = $2`, cluster, channelUID)
	return err
}

func (s *Store) PutDelegationGrant(ctx context.Context, cluster, grantee, parentAgent, parentSessionID, owner string) error {
	if cluster == "" || grantee == "" || parentAgent == "" || parentSessionID == "" || owner == "" {
		return invalid("cluster, grantee, parent agent, parent session id and owner")
	}
	// Sweep what has expired in this cluster on the way: grants are few and
	// written rarely, so this is cheaper than a sweeper of its own.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agents_delegation_grants WHERE cluster = $1 AND expires_at <= now()`, cluster); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agents_delegation_grants (cluster, grantee, parent_agent, parent_session_id, owner, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + $6::interval)
		ON CONFLICT (cluster, grantee, parent_agent, parent_session_id, owner)
		DO UPDATE SET expires_at = EXCLUDED.expires_at`,
		cluster, grantee, parentAgent, parentSessionID, owner, store.DelegationGrantTTL.String())
	return err
}

func (s *Store) HasDelegationGrant(ctx context.Context, cluster, grantee, parentAgent, parentSessionID, owner string) (bool, error) {
	if cluster == "" || grantee == "" || parentAgent == "" || parentSessionID == "" || owner == "" {
		return false, nil
	}
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM agents_delegation_grants
			WHERE cluster = $1 AND grantee = $2 AND parent_agent = $3 AND parent_session_id = $4 AND owner = $5
			  AND expires_at > now()
		)`,
		cluster, grantee, parentAgent, parentSessionID, owner).Scan(&exists)
	return exists, err
}

func (s *Store) DeleteDelegationGrantsBySession(ctx context.Context, cluster, parentAgent, parentSessionID string) error {
	if cluster == "" || parentAgent == "" || parentSessionID == "" {
		return invalid("cluster, parent agent and parent session id")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_delegation_grants WHERE cluster = $1 AND parent_agent = $2 AND parent_session_id = $3`, cluster, parentAgent, parentSessionID)
	return err
}

func (s *Store) DeleteDelegationGrantsByAgent(ctx context.Context, cluster, parentAgent string) error {
	if cluster == "" || parentAgent == "" {
		return invalid("cluster and parent agent")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_delegation_grants WHERE cluster = $1 AND parent_agent = $2`, cluster, parentAgent)
	return err
}

func hasHTTPURLScheme(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://")
}

func (s *Store) UpsertSessionPullRequests(ctx context.Context, cluster, agentName, sessionID string, prs []store.SessionPullRequest) (bool, error) {
	if cluster == "" || agentName == "" || sessionID == "" {
		return false, invalid("cluster, agent name and session id")
	}
	if len(prs) == 0 {
		return false, nil
	}
	filtered := make([]store.SessionPullRequest, 0, len(prs))
	for _, pr := range prs {
		key := strings.TrimSpace(pr.Key)
		if key == "" || len(key) > store.MaxPullRequestKeyLength || pr.Number <= 0 || !hasHTTPURLScheme(pr.URL) {
			continue
		}
		pr.Key = key
		pr.URL = strings.TrimSpace(pr.URL)
		filtered = append(filtered, pr)
	}
	if len(filtered) == 0 {
		return false, nil
	}
	// Sort by primary key before locking rows to prevent Postgres 40P01
	// deadlocks when concurrent upserts overlap on the same session.
	slices.SortStableFunc(filtered, func(a, b store.SessionPullRequest) int {
		return strings.Compare(a.Key, b.Key)
	})
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	const upsertSQL = `
		INSERT INTO agents_session_pull_requests (
			cluster, agent_name, session_id, pr_key, url, provider, host, owner, repo,
			pr_number, title, title_priority, state, source, last_seen_seq, dismissed, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9,
			$10, $11, $12, $13, $14, $15, false, COALESCE($16::timestamptz, now())
		)
		ON CONFLICT (cluster, agent_name, session_id, pr_key) DO UPDATE SET
			url = CASE WHEN EXCLUDED.url <> '' THEN EXCLUDED.url ELSE agents_session_pull_requests.url END,
			provider = CASE WHEN EXCLUDED.provider <> '' THEN EXCLUDED.provider ELSE agents_session_pull_requests.provider END,
			host = CASE WHEN EXCLUDED.host <> '' THEN EXCLUDED.host ELSE agents_session_pull_requests.host END,
			owner = CASE WHEN EXCLUDED.owner <> '' THEN EXCLUDED.owner ELSE agents_session_pull_requests.owner END,
			repo = CASE WHEN EXCLUDED.repo <> '' THEN EXCLUDED.repo ELSE agents_session_pull_requests.repo END,
			pr_number = CASE WHEN EXCLUDED.pr_number > 0 THEN EXCLUDED.pr_number ELSE agents_session_pull_requests.pr_number END,
			title = CASE
				WHEN EXCLUDED.title <> '' AND EXCLUDED.title_priority >= agents_session_pull_requests.title_priority
				THEN EXCLUDED.title
				ELSE agents_session_pull_requests.title
			END,
			title_priority = CASE
				WHEN EXCLUDED.title <> '' AND EXCLUDED.title_priority >= agents_session_pull_requests.title_priority
				THEN EXCLUDED.title_priority
				ELSE agents_session_pull_requests.title_priority
			END,
			state = CASE WHEN EXCLUDED.state <> '' THEN EXCLUDED.state ELSE agents_session_pull_requests.state END,
			source = CASE
				WHEN EXCLUDED.source = '' THEN agents_session_pull_requests.source
				WHEN agents_session_pull_requests.source = '' THEN EXCLUDED.source
				WHEN (CASE EXCLUDED.source WHEN 'code' THEN 3 WHEN 'tool' THEN 2 WHEN 'message' THEN 1 ELSE 0 END)
				  >= (CASE agents_session_pull_requests.source WHEN 'code' THEN 3 WHEN 'tool' THEN 2 WHEN 'message' THEN 1 ELSE 0 END)
				THEN EXCLUDED.source
				ELSE agents_session_pull_requests.source
			END,
			last_seen_seq = GREATEST(agents_session_pull_requests.last_seen_seq, EXCLUDED.last_seen_seq),
			updated_at = GREATEST(agents_session_pull_requests.updated_at, EXCLUDED.updated_at)
		WHERE NOT agents_session_pull_requests.dismissed
		  AND (
			(EXCLUDED.url <> '' AND EXCLUDED.url IS DISTINCT FROM agents_session_pull_requests.url)
			OR (EXCLUDED.provider <> '' AND EXCLUDED.provider IS DISTINCT FROM agents_session_pull_requests.provider)
			OR (EXCLUDED.host <> '' AND EXCLUDED.host IS DISTINCT FROM agents_session_pull_requests.host)
			OR (EXCLUDED.owner <> '' AND EXCLUDED.owner IS DISTINCT FROM agents_session_pull_requests.owner)
			OR (EXCLUDED.repo <> '' AND EXCLUDED.repo IS DISTINCT FROM agents_session_pull_requests.repo)
			OR (EXCLUDED.pr_number > 0 AND EXCLUDED.pr_number IS DISTINCT FROM agents_session_pull_requests.pr_number)
			OR (EXCLUDED.title <> '' AND EXCLUDED.title_priority >= agents_session_pull_requests.title_priority AND (EXCLUDED.title IS DISTINCT FROM agents_session_pull_requests.title OR EXCLUDED.title_priority IS DISTINCT FROM agents_session_pull_requests.title_priority))
			OR (EXCLUDED.state <> '' AND EXCLUDED.state IS DISTINCT FROM agents_session_pull_requests.state)
			OR (EXCLUDED.source <> '' AND (agents_session_pull_requests.source = '' OR (CASE EXCLUDED.source WHEN 'code' THEN 3 WHEN 'tool' THEN 2 WHEN 'message' THEN 1 ELSE 0 END) >= (CASE agents_session_pull_requests.source WHEN 'code' THEN 3 WHEN 'tool' THEN 2 WHEN 'message' THEN 1 ELSE 0 END)) AND EXCLUDED.source IS DISTINCT FROM agents_session_pull_requests.source)
			OR EXCLUDED.last_seen_seq > agents_session_pull_requests.last_seen_seq
		  )
		RETURNING 1`

	changed := false
	for _, pr := range filtered {
		var updatedAt any
		if !pr.UpdatedAt.IsZero() {
			updatedAt = pr.UpdatedAt.UTC()
		}
		var one int
		err := tx.QueryRowContext(ctx, upsertSQL,
			cluster, agentName, sessionID, pr.Key, pr.URL, pr.Provider, pr.Host, pr.Owner, pr.Repo,
			pr.Number, pr.Title, pr.TitlePriority, pr.State, pr.Source, pr.LastSeenSeq, updatedAt,
		).Scan(&one)
		if err == nil {
			changed = true
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("upsert session pull request: %w", err)
		}
	}

	res, err := tx.ExecContext(ctx, `
		DELETE FROM agents_session_pull_requests
		WHERE cluster = $1 AND agent_name = $2 AND session_id = $3 AND NOT dismissed
		  AND pr_key IN (
			SELECT pr_key FROM agents_session_pull_requests
			WHERE cluster = $1 AND agent_name = $2 AND session_id = $3 AND NOT dismissed
			ORDER BY last_seen_seq DESC, updated_at DESC, pr_number DESC, pr_key ASC
			OFFSET $4
		  )`,
		cluster, agentName, sessionID, store.MaxTrackedPullRequests,
	)
	if err != nil {
		return false, fmt.Errorf("prune session pull requests: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		changed = true
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return changed, nil
}

func (s *Store) ListSessionPullRequests(ctx context.Context, cluster, agentName, sessionID string, includeDismissed bool) ([]store.SessionPullRequest, error) {
	if cluster == "" || agentName == "" || sessionID == "" {
		return nil, invalid("cluster, agent name and session id")
	}
	query := `
		SELECT pr_key, url, provider, host, owner, repo, pr_number, title, title_priority, state, source, last_seen_seq, dismissed, updated_at
		FROM agents_session_pull_requests
		WHERE cluster = $1 AND agent_name = $2 AND session_id = $3`
	if !includeDismissed {
		query += ` AND NOT dismissed`
	}
	query += ` ORDER BY last_seen_seq DESC, updated_at DESC, pr_number DESC, pr_key ASC`
	rows, err := s.db.QueryContext(ctx, query, cluster, agentName, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.SessionPullRequest{}
	for rows.Next() {
		var pr store.SessionPullRequest
		if err := rows.Scan(
			&pr.Key, &pr.URL, &pr.Provider, &pr.Host, &pr.Owner, &pr.Repo,
			&pr.Number, &pr.Title, &pr.TitlePriority, &pr.State, &pr.Source, &pr.LastSeenSeq, &pr.Dismissed, &pr.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, pr)
	}
	return out, rows.Err()
}

func (s *Store) DismissSessionPullRequest(ctx context.Context, cluster, agentName, sessionID string, pr store.SessionPullRequest) error {
	pr.Key = strings.TrimSpace(pr.Key)
	if cluster == "" || agentName == "" || sessionID == "" || pr.Key == "" {
		return invalid("cluster, agent name, session id and pr key")
	}
	if len(pr.Key) > store.MaxPullRequestKeyLength {
		return invalid("pr key length")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agents_session_pull_requests (
			cluster, agent_name, session_id, pr_key, url, provider, host, owner, repo,
			pr_number, title, title_priority, state, source, last_seen_seq, dismissed, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9,
			$10, $11, $12, $13, $14, $15, true, now()
		)
		ON CONFLICT (cluster, agent_name, session_id, pr_key) DO UPDATE SET
			dismissed = true,
			updated_at = now()`,
		cluster, agentName, sessionID, pr.Key, pr.URL, pr.Provider, pr.Host, pr.Owner, pr.Repo,
		pr.Number, pr.Title, pr.TitlePriority, pr.State, pr.Source, pr.LastSeenSeq,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM agents_session_pull_requests
		WHERE cluster = $1 AND agent_name = $2 AND session_id = $3 AND dismissed
		  AND pr_key IN (
			SELECT pr_key FROM agents_session_pull_requests
			WHERE cluster = $1 AND agent_name = $2 AND session_id = $3 AND dismissed
			ORDER BY updated_at DESC, pr_key ASC
			OFFSET $4
		  )`,
		cluster, agentName, sessionID, store.MaxDismissedPullRequests,
	); err != nil {
		return fmt.Errorf("prune dismissed pull requests: %w", err)
	}
	return tx.Commit()
}

func (s *Store) DeleteSessionPullRequestsBySession(ctx context.Context, cluster, agentName, sessionID string) error {
	if cluster == "" || agentName == "" || sessionID == "" {
		return invalid("cluster, agent name and session id")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_session_pull_requests WHERE cluster = $1 AND agent_name = $2 AND session_id = $3`, cluster, agentName, sessionID)
	return err
}

func (s *Store) DeleteSessionPullRequestsByAgent(ctx context.Context, cluster, agentName string) error {
	if cluster == "" || agentName == "" {
		return invalid("cluster and agent name")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents_session_pull_requests WHERE cluster = $1 AND agent_name = $2`, cluster, agentName)
	return err
}
