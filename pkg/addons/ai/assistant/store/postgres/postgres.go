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

// Package postgres is the assistant store on Postgres, through lib/pq and
// database/sql.
//
// The schema is one embedded file applied on Open under an advisory lock, so
// replicas starting together do not race. Sequences are allocated by
// incrementing a counter on the session row inside the appending
// transaction, which also serializes appends to one session. Journal
// watchers are woken by LISTEN/NOTIFY across replicas, with a slow poll
// standing in while the listening connection is down.
//
// Timestamps that decide something — leases, expiry — come from the
// database clock, so replicas with skewed clocks agree.
package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/feed"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/internal/storeutil"
	"github.com/railgrid/railgrid/pkg/addons/sdk/presence"
)

//go:embed schema.sql
var schema string

// schemaLock is the advisory lock key the schema is applied under.
const schemaLock = 7428091361029384756

// NotifyChannel is the LISTEN/NOTIFY channel journal arrivals are announced
// on. The payload is the session's watch key.
const NotifyChannel = "assistant_events"

// TurnsNotifyChannel is the channel a turn's creation and status changes are
// announced on, by a trigger in the schema; the payload is turnNotice.
const TurnsNotifyChannel = "assistant_turns"

// EphemeralNotifyChannel carries live-only events (Seq 0) across replicas via
// LISTEN/NOTIFY without touching durable tables.
const EphemeralNotifyChannel = "assistant_ephemeral"

// PresenceNotifyChannel carries ephemeral viewer presence events across
// replicas via LISTEN/NOTIFY without touching durable tables.
const PresenceNotifyChannel = "assistant_presence"

// maxEphemeralNotifyBytes keeps NOTIFY payloads safely below Postgres's 8000-byte limit.
const maxEphemeralNotifyBytes = 7500

// Presence notifications are best-effort and run through a bounded worker
// pool so bursty typing or reconnect storms cannot saturate s.db.
const (
	presenceNotifyQueueSize = 256
	presenceNotifyWorkers   = 1
	presenceNotifyTimeout   = time.Second
)

// DefaultPollInterval is how often watchers are woken while the listening
// connection is down.
const DefaultPollInterval = 5 * time.Second

// Options tune a store.
type Options struct {
	// PollInterval overrides DefaultPollInterval.
	PollInterval time.Duration
}

// Store is the Postgres store.
type Store struct {
	db *sql.DB
	// dsn is kept because LISTEN needs a dedicated connection: a pooled
	// connection can be handed to someone else between notifications, which
	// silently drops the subscription.
	dsn string

	instanceID         string
	watchers           storeutil.Broadcaster
	ephemeral          storeutil.EventBroadcaster
	turnFeed           feed.Feed[store.TurnChange]
	presenceMu         sync.RWMutex
	presenceNext       uint64
	presenceSubs       map[uint64]func(string)
	presenceNotifyOnce sync.Once
	presenceNotifyCh   chan string
	presenceNotifyWG   sync.WaitGroup
	presenceNotifyStop context.CancelFunc
	listenOnce         sync.Once
	listener           *pq.Listener
	listening          atomic.Bool
	eventsListening    atomic.Bool

	stop chan struct{}
	done chan struct{}
}

var _ store.Store = &Store{}

// Open connects, applies the schema and starts the watcher fallback poll.
func Open(ctx context.Context, dsn string, opts Options) (*Store, error) {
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
	interval := opts.PollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	s := &Store{db: db, dsn: dsn, instanceID: rand.Text()[:8], stop: make(chan struct{}), done: make(chan struct{})}
	s.turnFeed.Resync = store.TurnChange{Resync: true}
	go s.poll(interval)
	return s, nil
}

func applySchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("apply assistant schema: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(schemaLock)); err != nil {
		return fmt.Errorf("lock assistant schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply assistant schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("apply assistant schema: %w", err)
	}
	return nil
}

// Close stops the poll and the listener and closes the pool.
func (s *Store) Close() error {
	select {
	case <-s.stop:
		return nil
	default:
	}
	close(s.stop)
	<-s.done
	// Taking the once makes a Watch or PublishPresence racing with Close
	// either finish starting before we tear down, or never start.
	s.listenOnce.Do(func() {})
	s.presenceNotifyOnce.Do(func() {})
	if s.presenceNotifyStop != nil {
		s.presenceNotifyStop()
	}
	s.presenceNotifyWG.Wait()
	if s.listener != nil {
		_ = s.listener.Close()
	}
	s.presenceMu.Lock()
	clear(s.presenceSubs)
	s.presenceMu.Unlock()
	return s.db.Close()
}

// Transactions.

func (s *Store) inTx(ctx context.Context, opts *sql.TxOptions, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// pgCode returns the SQLSTATE and constraint of a Postgres error.
func pgCode(err error) (code, constraint string) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return string(pqErr.Code), pqErr.Constraint
	}
	return "", ""
}

const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
)

// Arguments and scanning.

func nullJSON(raw []byte) any {
	raw = storeutil.SanitizeJSON(raw)
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func timeOf(t sql.NullTime) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time.UTC()
}

type scanner interface{ Scan(dest ...any) error }

func queryAll[T any](ctx context.Context, q querier, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

const activeStatuses = `('queued', 'running', 'waiting')`

// Sessions.

const sessionColumns = `cluster, id, owner_kind, owner_name, owner_uid, created_by, visibility, title, runtime, model,
	settings, runtime_state, archived, event_seq, item_seq, created_at, updated_at`

const sessionSelectColumns = `s.cluster, s.id, s.owner_kind, s.owner_name, s.owner_uid, s.created_by, s.visibility, s.title, s.runtime, s.model,
	s.settings, s.runtime_state, s.archived, s.event_seq, s.item_seq, s.created_at, s.updated_at,
	COALESCE(at.id, '') AS active_turn_id, COALESCE(at.status, '') AS active_turn_status,
	COALESCE(CASE WHEN at.status = 'waiting' THEN (
		SELECT r.kind FROM assistant_requests r
		WHERE r.cluster = s.cluster AND r.session_id = s.id AND r.turn_id = at.id AND r.state = 'pending'
		ORDER BY r.created_at DESC, r.id DESC
		LIMIT 1
	) END, '') AS active_request_kind`

const sessionActiveTurnJoin = `LEFT JOIN assistant_turns at ON at.cluster = s.cluster AND at.session_id = s.id AND at.status IN ` + activeStatuses

func scanSession(row scanner) (assistant.Session, error) {
	var s assistant.Session
	var settings, runtimeState []byte
	err := row.Scan(&s.Scope.Cluster, &s.ID, &s.Scope.OwnerKind, &s.Scope.Owner, &s.Scope.OwnerUID, &s.CreatedBy,
		&s.Visibility, &s.Title, &s.Runtime, &s.Model, &settings, &runtimeState, &s.Archived,
		&s.EventSeq, &s.ItemSeq, &s.CreatedAt, &s.UpdatedAt)
	s.Settings, s.RuntimeState = settings, runtimeState
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	return s, err
}

func scanSessionWithActiveTurn(row scanner) (assistant.Session, error) {
	return scanSessionWithActiveTurnExtra(row)
}

func scanSessionWithActiveTurnExtra(row scanner, extra ...any) (assistant.Session, error) {
	var s assistant.Session
	var settings, runtimeState []byte
	var activeTurnStatus string
	var activeRequestKind string
	dest := make([]any, 0, 20+len(extra))
	dest = append(dest,
		&s.Scope.Cluster, &s.ID, &s.Scope.OwnerKind, &s.Scope.Owner, &s.Scope.OwnerUID, &s.CreatedBy,
		&s.Visibility, &s.Title, &s.Runtime, &s.Model, &settings, &runtimeState, &s.Archived,
		&s.EventSeq, &s.ItemSeq, &s.CreatedAt, &s.UpdatedAt, &s.ActiveTurnID, &activeTurnStatus, &activeRequestKind,
	)
	dest = append(dest, extra...)
	err := row.Scan(dest...)
	s.ActiveTurnStatus = assistant.TurnStatus(activeTurnStatus)
	s.ActiveRequestKind = assistant.RequestKind(activeRequestKind)
	s.Settings, s.RuntimeState = settings, runtimeState
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	return s, err
}

// ownerMatch is the WHERE clause that pins a row to a scope, for parameters
// $1..$4.
const ownerMatch = `cluster = $1 AND owner_kind = $2 AND owner_name = $3 AND owner_uid = $4`
const sOwnerMatch = `s.cluster = $1 AND s.owner_kind = $2 AND s.owner_name = $3 AND s.owner_uid = $4`

func scopeArgs(scope assistant.Scope, more ...any) []any {
	return append([]any{scope.Cluster, scope.OwnerKind, scope.Owner, scope.OwnerUID}, more...)
}

// sVisibleTo is the viewer filter on aliased assistant_sessions rows (s) for
// parameters $5 (system) and $6 (user).
const sVisibleTo = `($5 OR s.visibility = 'shared' OR s.created_by = $6)`

// sVisibleSession filters out hidden sessions on aliased assistant_sessions
// rows (s) and matches the assistant_sessions_owner_visible partial index.
const sVisibleSession = `AND COALESCE(s.settings->'hidden', 'false'::jsonb) <> 'true'::jsonb`

func (s *Store) CreateSession(ctx context.Context, session assistant.Session) (assistant.Session, error) {
	session, err := storeutil.Session(session)
	if err != nil {
		return assistant.Session{}, err
	}
	saved, err := scanSession(s.db.QueryRowContext(ctx, `
		INSERT INTO assistant_sessions (`+sessionColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12::jsonb, $13, 0, 0, now(), now())
		RETURNING `+sessionColumns,
		session.Scope.Cluster, session.ID, session.Scope.OwnerKind, session.Scope.Owner, session.Scope.OwnerUID,
		session.CreatedBy, session.Visibility, session.Title, session.Runtime, session.Model,
		nullJSON(session.Settings), nullJSON(session.RuntimeState), session.Archived))
	if code, _ := pgCode(err); code == uniqueViolation {
		return assistant.Session{}, fmt.Errorf("session %s: %w", session.ID, store.ErrExists)
	}
	if err != nil {
		return assistant.Session{}, fmt.Errorf("create session: %w", err)
	}
	return saved, nil
}

func (s *Store) GetSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (assistant.Session, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Session{}, err
	}
	session, err := scanSessionWithActiveTurn(s.db.QueryRowContext(ctx, `
		SELECT `+sessionSelectColumns+` FROM assistant_sessions s
		`+sessionActiveTurnJoin+`
		WHERE `+sOwnerMatch+` AND `+sVisibleTo+` AND s.id = $7`,
		scopeArgs(scope, viewer.System, viewer.User, id)...))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Session{}, fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Session{}, fmt.Errorf("get session: %w", err)
	}
	return session, nil
}

func (s *Store) ListSessions(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, opts store.ListSessionsOptions) (store.SessionPage, error) {
	if err := storeutil.Scope(scope); err != nil {
		return store.SessionPage{}, err
	}
	if err := storeutil.ListSessionsOptions(opts); err != nil {
		return store.SessionPage{}, err
	}
	limit := store.ClampLimit(opts.Limit)
	var settingsFilter any
	if len(opts.SettingsMatch) > 0 {
		raw, err := json.Marshal(opts.SettingsMatch)
		if err != nil {
			return store.SessionPage{}, fmt.Errorf("encode settings filter: %w", err)
		}
		settingsFilter = nullJSON(raw)
	}
	var afterTime any
	var afterID string
	if opts.Continue != "" {
		at, id, err := storeutil.DecodeCursor(opts.Continue)
		if err != nil {
			return store.SessionPage{}, err
		}
		afterTime, afterID = at, id
	}
	if q := storeutil.NormalizeSearchQuery(opts.Query); q != "" {
		return s.searchSessions(ctx, scope, viewer, opts, q, settingsFilter, afterTime, afterID, limit)
	}
	hiddenPred := ""
	if !opts.IncludeHidden {
		hiddenPred = sVisibleSession
	}
	sessions, err := queryAll(ctx, s.db, scanSessionWithActiveTurn, `
		SELECT `+sessionSelectColumns+` FROM assistant_sessions s
		`+sessionActiveTurnJoin+`
		WHERE `+sOwnerMatch+` AND `+sVisibleTo+` AND s.archived = $7
		  AND ($8 = '' OR s.visibility = $8)
		  AND ($9::jsonb IS NULL OR s.settings @> $9::jsonb)
		  `+hiddenPred+`
		  AND ($10::timestamptz IS NULL OR (s.updated_at, s.id) < ($10::timestamptz, $11))
		ORDER BY s.updated_at DESC, s.id DESC
		LIMIT $12`,
		scopeArgs(scope, viewer.System, viewer.User, opts.Archived, string(opts.Visibility), settingsFilter, afterTime, afterID, limit+1)...)
	if err != nil {
		return store.SessionPage{}, fmt.Errorf("list sessions: %w", err)
	}
	page := store.SessionPage{Sessions: sessions}
	if len(sessions) > limit {
		page.Sessions = sessions[:limit]
		last := page.Sessions[limit-1]
		page.Continue = storeutil.EncodeCursor(last.UpdatedAt, last.ID)
	}
	return page, nil
}

// Search SQL expressions must match the GIN expression indexes in schema.sql
// verbatim so Postgres plans index scans.
const (
	sessionTitleSearchVec = `to_tsvector('simple', regexp_replace(left(s.title, 4096), '[^[:alnum:]]+', ' ', 'g'))`
	itemContentSearchVec  = `to_tsvector('simple', regexp_replace(left(i.content, 200000), '[^[:alnum:]]+', ' ', 'g'))`
	searchableItemWhere   = `i.type IN ('user_message', 'agent_message') AND i.content <> ''`
)

type sessionSearchRow struct {
	session    assistant.Session
	titleMatch bool
	hitSeq     int64
	hitType    string
	hitContent string
}

func scanSessionSearchRow(row scanner) (sessionSearchRow, error) {
	var r sessionSearchRow
	var err error
	r.session, err = scanSessionWithActiveTurnExtra(row, &r.titleMatch, &r.hitSeq, &r.hitType, &r.hitContent)
	return r, err
}

func (s *Store) searchSessions(
	ctx context.Context,
	scope assistant.Scope,
	viewer assistant.Viewer,
	opts store.ListSessionsOptions,
	q string,
	settingsFilter any,
	afterTime any,
	afterID string,
	limit int,
) (store.SessionPage, error) {
	args := scopeArgs(scope, viewer.System, viewer.User, opts.Archived, string(opts.Visibility), settingsFilter, afterTime, afterID, limit+1)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	tokens := storeutil.SearchTokens(q)
	lowerArg := addArg(strings.ToLower(q))

	var titleMatchExpr, searchPred, lateralSQL string
	if len(tokens) > 0 {
		allParts := make([]string, len(tokens))
		anyParts := make([]string, len(tokens))
		for i, tok := range tokens {
			allParts[i] = tok + ":*"
			anyParts[i] = tok + ":*"
		}
		tsqAllArg := addArg(strings.Join(allParts, " & "))
		tsqAnyArg := addArg(strings.Join(anyParts, " | "))
		titleMatchExpr = `(` + sessionTitleSearchVec + ` @@ to_tsquery('simple', ` + tsqAnyArg + `) OR strpos(lower(s.title), ` + lowerArg + `) > 0)`
		if len(tokens) == 1 {
			searchPred = `(` + sessionTitleSearchVec + ` @@ to_tsquery('simple', ` + tsqAllArg + `)
				OR strpos(lower(s.title), ` + lowerArg + `) > 0
				OR EXISTS (SELECT 1 FROM assistant_items i
					WHERE i.cluster = s.cluster AND i.session_id = s.id
					  AND ` + searchableItemWhere + `
					  AND ` + itemContentSearchVec + ` @@ to_tsquery('simple', ` + tsqAllArg + `)))`
		} else {
			clauses := make([]string, len(tokens))
			for i, tok := range tokens {
				tokArg := addArg(tok + ":*")
				clauses[i] = `(` + sessionTitleSearchVec + ` @@ to_tsquery('simple', ` + tokArg + `)
					OR EXISTS (SELECT 1 FROM assistant_items i
						WHERE i.cluster = s.cluster AND i.session_id = s.id
						  AND ` + searchableItemWhere + `
						  AND ` + itemContentSearchVec + ` @@ to_tsquery('simple', ` + tokArg + `)))`
			}
			searchPred = `(strpos(lower(s.title), ` + lowerArg + `) > 0 OR (` + strings.Join(clauses, ` AND `) + `))`
		}
		lateralSQL = `
		LEFT JOIN LATERAL (
			SELECT i.seq, i.type, left(i.content, 200000) AS content
			FROM assistant_items i
			WHERE i.cluster = m.cluster AND i.session_id = m.id
			  AND ` + searchableItemWhere + `
			  AND ` + itemContentSearchVec + ` @@ to_tsquery('simple', ` + tsqAnyArg + `)
			ORDER BY (` + itemContentSearchVec + ` @@ to_tsquery('simple', ` + tsqAllArg + `)) DESC, i.seq DESC
			LIMIT 1
		) hit ON true`
	} else {
		titleMatchExpr = `(strpos(lower(s.title), ` + lowerArg + `) > 0)`
		searchPred = `(strpos(lower(s.title), ` + lowerArg + `) > 0
			OR EXISTS (SELECT 1 FROM assistant_items i
				WHERE i.cluster = s.cluster AND i.session_id = s.id
				  AND ` + searchableItemWhere + `
				  AND strpos(lower(left(i.content, 200000)), ` + lowerArg + `) > 0))`
		lateralSQL = `
		LEFT JOIN LATERAL (
			SELECT i.seq, i.type, left(i.content, 200000) AS content
			FROM assistant_items i
			WHERE i.cluster = m.cluster AND i.session_id = m.id
			  AND ` + searchableItemWhere + `
			  AND strpos(lower(left(i.content, 200000)), ` + lowerArg + `) > 0
			ORDER BY i.seq DESC
			LIMIT 1
		) hit ON true`
	}

	hiddenPred := ""
	if !opts.IncludeHidden {
		hiddenPred = sVisibleSession
	}
	query := `
		WITH matched AS (
			SELECT ` + sessionSelectColumns + `,
				` + titleMatchExpr + ` AS title_match
			FROM assistant_sessions s
			` + sessionActiveTurnJoin + `
			WHERE ` + sOwnerMatch + ` AND ` + sVisibleTo + ` AND s.archived = $7
			  AND ($8 = '' OR s.visibility = $8)
			  AND ($9::jsonb IS NULL OR s.settings @> $9::jsonb)
			  ` + hiddenPred + `
			  AND ($10::timestamptz IS NULL OR (s.updated_at, s.id) < ($10::timestamptz, $11))
			  AND ` + searchPred + `
			ORDER BY s.updated_at DESC, s.id DESC
			LIMIT $12
		)
		SELECT m.*, COALESCE(hit.seq, 0), COALESCE(hit.type, ''), COALESCE(hit.content, '')
		FROM matched m` + lateralSQL + `
		ORDER BY m.updated_at DESC, m.id DESC`

	rows, err := queryAll(ctx, s.db, scanSessionSearchRow, query, args...)
	if err != nil {
		return store.SessionPage{}, fmt.Errorf("search sessions: %w", err)
	}
	page := store.SessionPage{
		Sessions: make([]assistant.Session, 0, min(len(rows), limit)),
		Matches:  map[string]store.SessionMatch{},
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	for _, r := range rows {
		page.Sessions = append(page.Sessions, r.session)
		match := store.SessionMatch{}
		switch {
		case r.titleMatch && r.hitSeq > 0:
			match.MatchedIn = "both"
		case r.titleMatch:
			match.MatchedIn = "title"
		default:
			match.MatchedIn = "content"
		}
		if r.hitSeq > 0 {
			match.Snippet = storeutil.ExtractSnippet(r.hitContent, q, storeutil.SearchSnippetMaxRunes)
			match.ItemSeq = r.hitSeq
			match.ItemType = assistant.ItemType(r.hitType)
		}
		page.Matches[r.session.ID] = match
	}
	if hasMore && len(page.Sessions) > 0 {
		last := page.Sessions[len(page.Sessions)-1]
		page.Continue = storeutil.EncodeCursor(last.UpdatedAt, last.ID)
	}
	return page, nil
}

func (s *Store) UpdateSession(ctx context.Context, scope assistant.Scope, id string, update store.SessionUpdate) (assistant.Session, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Session{}, err
	}
	update, err := storeutil.SessionUpdate(update)
	if err != nil {
		return assistant.Session{}, err
	}
	args := scopeArgs(scope, id)
	set := []string{"updated_at = now()"}
	add := func(column, cast string, value any) {
		args = append(args, value)
		set = append(set, fmt.Sprintf("%s = $%d%s", column, len(args), cast))
	}
	if update.Title != nil {
		add("title", "", *update.Title)
	}
	if update.Visibility != nil {
		add("visibility", "", *update.Visibility)
	}
	if update.Model != nil {
		add("model", "", *update.Model)
	}
	if update.Settings != nil {
		add("settings", "::jsonb", nullJSON(update.Settings))
	}
	if len(update.SettingsPatch) > 0 {
		args = append(args, string(update.SettingsPatch))
		p := len(args)
		set = append(set, fmt.Sprintf(`settings = CASE
			WHEN settings IS NULL OR settings = 'null'::jsonb THEN $%d::jsonb
			WHEN jsonb_typeof(settings) = 'object' THEN settings || $%d::jsonb
			ELSE settings
		END`, p, p))
	}
	if update.RuntimeState != nil {
		add("runtime_state", "::jsonb", nullJSON(update.RuntimeState))
	}
	if update.Archived != nil {
		add("archived", "", *update.Archived)
	}
	where := ownerMatch + " AND id = $5"
	if update.ExpectedTitle != nil {
		args = append(args, *update.ExpectedTitle)
		where += fmt.Sprintf(" AND title = $%d", len(args))
	}
	session, err := scanSessionWithActiveTurn(s.db.QueryRowContext(ctx, `
		WITH updated AS (
			UPDATE assistant_sessions SET `+strings.Join(set, ", ")+`
			WHERE `+where+`
			RETURNING `+sessionColumns+`
		)
		SELECT `+sessionSelectColumns+` FROM updated s
		`+sessionActiveTurnJoin, args...))
	if errors.Is(err, sql.ErrNoRows) {
		if update.ExpectedTitle != nil {
			var exists int
			checkErr := s.db.QueryRowContext(ctx, `SELECT 1 FROM assistant_sessions WHERE `+ownerMatch+` AND id = $5`, scopeArgs(scope, id)...).Scan(&exists)
			if checkErr == nil {
				return assistant.Session{}, fmt.Errorf("session %s title changed: %w", id, store.ErrConflict)
			}
			if !errors.Is(checkErr, sql.ErrNoRows) {
				return assistant.Session{}, fmt.Errorf("check session %s: %w", id, checkErr)
			}
		}
		return assistant.Session{}, fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Session{}, fmt.Errorf("update session: %w", err)
	}
	return session, nil
}

func (s *Store) DeleteSession(ctx context.Context, scope assistant.Scope, id string) error {
	if err := storeutil.Scope(scope); err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM assistant_sessions WHERE `+ownerMatch+` AND id = $5`, scopeArgs(scope, id)...)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("delete session: %w", err)
	} else if n == 0 {
		return fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	return nil
}

// Turns.

const turnColumns = `cluster, id, session_id, actor, actor_groups, trigger, client_request_id, mode, status, parent_turn_id,
	checkpoint, revision, lease_owner, lease_until, cancel_requested,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usd_micros, usage_completeness, cost_basis,
	result, error, created_at, started_at, running_since, finished_at, worked_ms`

func scanTurn(row scanner) (assistant.Turn, error) {
	var t assistant.Turn
	var clientRequestID sql.NullString
	var actorGroups, checkpoint, result, turnErr []byte
	var leaseUntil, startedAt, runningSince, finishedAt sql.NullTime
	err := row.Scan(&t.Cluster, &t.ID, &t.SessionID, &t.Actor, &actorGroups, &t.Trigger, &clientRequestID, &t.Mode, &t.Status,
		&t.ParentTurnID, &checkpoint, &t.Revision, &t.LeaseOwner, &leaseUntil, &t.CancelRequested,
		&t.Usage.InputTokens, &t.Usage.OutputTokens, &t.Usage.CacheReadTokens, &t.Usage.CacheWriteTokens, &t.Usage.USDMicros, &t.Usage.Completeness, &t.Usage.CostBasis,
		&result, &turnErr, &t.CreatedAt, &startedAt, &runningSince, &finishedAt, &t.WorkedMS)
	if len(actorGroups) > 0 {
		if unmarshalErr := json.Unmarshal(actorGroups, &t.ActorGroups); unmarshalErr != nil && err == nil {
			err = fmt.Errorf("decode actor_groups: %w", unmarshalErr)
		}
		if len(t.ActorGroups) == 0 {
			t.ActorGroups = nil
		}
	}
	t.ClientRequestID = clientRequestID.String
	t.Checkpoint, t.Result, t.Error = checkpoint, result, turnErr
	t.LeaseUntil, t.StartedAt, t.RunningSince, t.FinishedAt = timeOf(leaseUntil), timeOf(startedAt), timeOf(runningSince), timeOf(finishedAt)
	t.CreatedAt = t.CreatedAt.UTC()
	return t, err
}

func (s *Store) turnByRequest(ctx context.Context, q querier, cluster, sessionID, clientRequestID string) (assistant.Turn, error) {
	return scanTurn(q.QueryRowContext(ctx, `
		SELECT `+turnColumns+` FROM assistant_turns
		WHERE cluster = $1 AND session_id = $2 AND client_request_id = $3`, cluster, sessionID, clientRequestID))
}

func (s *Store) CreateTurn(ctx context.Context, turn assistant.Turn) (assistant.Turn, bool, error) {
	turn, err := storeutil.Turn(turn)
	if err != nil {
		return assistant.Turn{}, false, err
	}
	if turn.ClientRequestID != "" {
		existing, err := s.turnByRequest(ctx, s.db, turn.Cluster, turn.SessionID, turn.ClientRequestID)
		if err == nil {
			return existing, false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return assistant.Turn{}, false, fmt.Errorf("create turn: %w", err)
		}
	}
	var actorGroupsJSON []byte
	if len(turn.ActorGroups) > 0 {
		var marshalErr error
		actorGroupsJSON, marshalErr = json.Marshal(turn.ActorGroups)
		if marshalErr != nil {
			return assistant.Turn{}, false, fmt.Errorf("encode actor_groups: %w", marshalErr)
		}
	}
	saved, err := scanTurn(s.db.QueryRowContext(ctx, `
		INSERT INTO assistant_turns (`+turnColumns+`)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11::jsonb, $12, '', NULL, false,
			$13, $14, $15, $16, $17, $18, $19, $20::jsonb, $21::jsonb, now(), $22, $23, $24, $25)
		RETURNING `+turnColumns,
		turn.Cluster, turn.ID, turn.SessionID, turn.Actor, nullJSON(actorGroupsJSON), turn.Trigger, nullText(turn.ClientRequestID), turn.Mode,
		turn.Status, turn.ParentTurnID, nullJSON(turn.Checkpoint), turn.Revision,
		turn.Usage.InputTokens, turn.Usage.OutputTokens, turn.Usage.CacheReadTokens, turn.Usage.CacheWriteTokens, turn.Usage.USDMicros, turn.Usage.Completeness, turn.Usage.CostBasis,
		nullJSON(turn.Result), nullJSON(turn.Error), nullTime(turn.StartedAt), nullTime(turn.RunningSince), nullTime(turn.FinishedAt), turn.WorkedMS))
	switch code, constraint := pgCode(err); {
	case err == nil:
		return saved, true, nil
	case code == foreignKeyViolation:
		return assistant.Turn{}, false, fmt.Errorf("session %s: %w", turn.SessionID, store.ErrNotFound)
	case code == uniqueViolation && (constraint == "assistant_turns_client_request" || constraint == "assistant_turns_one_active"):
		// Either index can reject a concurrent retry of the same request;
		// if that request's turn exists now, this create is a retry of it.
		if turn.ClientRequestID != "" {
			existing, err := s.turnByRequest(ctx, s.db, turn.Cluster, turn.SessionID, turn.ClientRequestID)
			if err == nil {
				return existing, false, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return assistant.Turn{}, false, fmt.Errorf("create turn: %w", err)
			}
		}
		return assistant.Turn{}, false, fmt.Errorf("session %s: %w", turn.SessionID, store.ErrTurnActive)
	case code == uniqueViolation:
		return assistant.Turn{}, false, fmt.Errorf("turn %s: %w", turn.ID, store.ErrExists)
	default:
		return assistant.Turn{}, false, fmt.Errorf("create turn: %w", err)
	}
}

func (s *Store) GetTurn(ctx context.Context, cluster, id string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", id); err != nil {
		return assistant.Turn{}, err
	}
	turn, err := scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumns+` FROM assistant_turns WHERE cluster = $1 AND id = $2`, cluster, id))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("get turn: %w", err)
	}
	return turn, nil
}

func (s *Store) ActiveTurn(ctx context.Context, cluster, sessionID string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return assistant.Turn{}, err
	}
	turn, err := scanTurn(s.db.QueryRowContext(ctx, `
		SELECT `+turnColumns+` FROM assistant_turns
		WHERE cluster = $1 AND session_id = $2 AND status IN `+activeStatuses, cluster, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Turn{}, fmt.Errorf("active turn of session %s: %w", sessionID, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("get active turn: %w", err)
	}
	return turn, nil
}

func (s *Store) UpdateTurn(ctx context.Context, turn assistant.Turn) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", turn.Cluster, "turn id", turn.ID); err != nil {
		return assistant.Turn{}, err
	}
	turn, err := storeutil.TurnFields(turn)
	if err != nil {
		return assistant.Turn{}, err
	}
	saved, err := scanTurn(s.db.QueryRowContext(ctx, `
		UPDATE assistant_turns SET
			status = $4, mode = $5, checkpoint = $6::jsonb,
			input_tokens = $7, output_tokens = $8, cache_read_tokens = $9, cache_write_tokens = $10, usd_micros = $11, usage_completeness = $12, cost_basis = $13,
			result = $14::jsonb, error = $15::jsonb, started_at = $16, running_since = $17, finished_at = $18, worked_ms = $19,
			revision = revision + 1,
			lease_owner = CASE WHEN $4 IN `+activeStatuses+` THEN lease_owner ELSE '' END,
			lease_until = CASE WHEN $4 IN `+activeStatuses+` THEN lease_until ELSE NULL END
		WHERE cluster = $1 AND id = $2 AND revision = $3
		RETURNING `+turnColumns,
		turn.Cluster, turn.ID, turn.Revision, turn.Status, turn.Mode, nullJSON(turn.Checkpoint),
		turn.Usage.InputTokens, turn.Usage.OutputTokens, turn.Usage.CacheReadTokens, turn.Usage.CacheWriteTokens, turn.Usage.USDMicros, turn.Usage.Completeness, turn.Usage.CostBasis,
		nullJSON(turn.Result), nullJSON(turn.Error), nullTime(turn.StartedAt), nullTime(turn.RunningSince), nullTime(turn.FinishedAt), turn.WorkedMS))
	if code, constraint := pgCode(err); code == uniqueViolation && constraint == "assistant_turns_one_active" {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turn.ID, store.ErrTurnActive)
	}
	if errors.Is(err, sql.ErrNoRows) {
		current, err := s.GetTurn(ctx, turn.Cluster, turn.ID)
		if err != nil {
			return assistant.Turn{}, err
		}
		return assistant.Turn{}, fmt.Errorf("turn %s at revision %d, not %d: %w", turn.ID, current.Revision, turn.Revision, store.ErrConflict)
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("update turn: %w", err)
	}
	return saved, nil
}

func leaseArgs(cluster, turnID, owner string, ttl time.Duration) ([]any, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "lease owner", owner); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("%w: lease ttl must be positive", store.ErrInvalid)
	}
	return []any{cluster, turnID, owner, ttl.Microseconds()}, nil
}

func (s *Store) AcquireLease(ctx context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error) {
	args, err := leaseArgs(cluster, turnID, owner, ttl)
	if err != nil {
		return assistant.Turn{}, err
	}
	turn, err := scanTurn(s.db.QueryRowContext(ctx, `
		UPDATE assistant_turns SET
			lease_owner = $3, lease_until = now() + $4::float8 * interval '1 microsecond', revision = revision + 1
		WHERE cluster = $1 AND id = $2 AND status IN `+activeStatuses+`
		  AND (lease_owner = '' OR lease_owner = $3 OR lease_until <= now())
		RETURNING `+turnColumns, args...))
	if errors.Is(err, sql.ErrNoRows) {
		current, err := s.GetTurn(ctx, cluster, turnID)
		switch {
		case err != nil:
			return assistant.Turn{}, err
		case !current.Status.Active():
			return assistant.Turn{}, fmt.Errorf("turn %s is %s: %w", turnID, current.Status, store.ErrTurnNotActive)
		default:
			return assistant.Turn{}, fmt.Errorf("turn %s held by %s: %w", turnID, current.LeaseOwner, store.ErrLeaseHeld)
		}
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("acquire lease: %w", err)
	}
	return turn, nil
}

func (s *Store) RenewLease(ctx context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error) {
	args, err := leaseArgs(cluster, turnID, owner, ttl)
	if err != nil {
		return assistant.Turn{}, err
	}
	turn, err := scanTurn(s.db.QueryRowContext(ctx, `
		UPDATE assistant_turns SET lease_until = now() + $4::float8 * interval '1 microsecond'
		WHERE cluster = $1 AND id = $2 AND status IN `+activeStatuses+` AND lease_owner = $3
		RETURNING `+turnColumns, args...))
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.GetTurn(ctx, cluster, turnID); err != nil {
			return assistant.Turn{}, err
		}
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrLeaseLost)
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("renew lease: %w", err)
	}
	return turn, nil
}

func (s *Store) ReleaseLease(ctx context.Context, cluster, turnID, owner string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "lease owner", owner); err != nil {
		return assistant.Turn{}, err
	}
	turn, err := scanTurn(s.db.QueryRowContext(ctx, `
		UPDATE assistant_turns SET lease_owner = '', lease_until = NULL
		WHERE cluster = $1 AND id = $2 AND status IN `+activeStatuses+` AND lease_owner = $3
		RETURNING `+turnColumns, cluster, turnID, owner))
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.GetTurn(ctx, cluster, turnID); err != nil {
			return assistant.Turn{}, err
		}
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrLeaseLost)
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("release lease: %w", err)
	}
	return turn, nil
}

func (s *Store) ListExpiredLeases(ctx context.Context, limit int) ([]assistant.Turn, error) {
	turns, err := queryAll(ctx, s.db, scanTurn, `
		SELECT `+turnColumns+` FROM assistant_turns
		WHERE status IN `+activeStatuses+` AND (lease_owner = '' OR lease_until <= now())
		ORDER BY created_at, id
		LIMIT $1`, store.ClampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list expired leases: %w", err)
	}
	return turns, nil
}

func (s *Store) RequestCancel(ctx context.Context, cluster, turnID string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID); err != nil {
		return assistant.Turn{}, err
	}
	turn, err := scanTurn(s.db.QueryRowContext(ctx, `
		UPDATE assistant_turns SET cancel_requested = true
		WHERE cluster = $1 AND id = $2 AND status IN `+activeStatuses+`
		RETURNING `+turnColumns, cluster, turnID))
	if errors.Is(err, sql.ErrNoRows) {
		return s.GetTurn(ctx, cluster, turnID)
	}
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("request cancel: %w", err)
	}
	return turn, nil
}

// Items.

const itemColumns = `cluster, session_id, seq, id, turn_id, type, role, status, phase, content, data, through_seq,
	created_at, updated_at`

func scanItem(row scanner) (assistant.Item, error) {
	var it assistant.Item
	var data []byte
	err := row.Scan(&it.Cluster, &it.SessionID, &it.Seq, &it.ID, &it.TurnID, &it.Type, &it.Role, &it.Status,
		&it.Phase, &it.Content, &data, &it.Through, &it.CreatedAt, &it.UpdatedAt)
	it.Data = data
	it.CreatedAt, it.UpdatedAt = it.CreatedAt.UTC(), it.UpdatedAt.UTC()
	return it, err
}

func (s *Store) AppendItem(ctx context.Context, item assistant.Item) (assistant.Item, error) {
	item, err := storeutil.Item(item)
	if err != nil {
		return assistant.Item{}, err
	}
	var saved assistant.Item
	err = s.inTx(ctx, nil, func(tx *sql.Tx) error {
		// Locking the session row first serializes appends to the session,
		// so the existence check below cannot race another append of the
		// same item.
		var lastSeq int64
		err := tx.QueryRowContext(ctx, `
			SELECT item_seq FROM assistant_sessions WHERE cluster = $1 AND id = $2 FOR UPDATE`,
			item.Cluster, item.SessionID).Scan(&lastSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("session %s: %w", item.SessionID, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		saved, err = scanItem(tx.QueryRowContext(ctx, `
			SELECT `+itemColumns+` FROM assistant_items WHERE cluster = $1 AND session_id = $2 AND id = $3`,
			item.Cluster, item.SessionID, item.ID))
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if item.Type == assistant.ItemCompaction && item.Through > lastSeq {
			return fmt.Errorf("%w: compaction through %d is past the transcript's end %d", store.ErrInvalid, item.Through, lastSeq)
		}
		saved, err = scanItem(tx.QueryRowContext(ctx, `
			WITH seq AS (
				UPDATE assistant_sessions SET item_seq = item_seq + 1, updated_at = now()
				WHERE cluster = $1 AND id = $2
				RETURNING item_seq
			)
			INSERT INTO assistant_items (`+itemColumns+`)
			SELECT $1, $2, seq.item_seq, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, now(), now() FROM seq
			RETURNING `+itemColumns,
			item.Cluster, item.SessionID, item.ID, item.TurnID, item.Type, item.Role, item.Status, item.Phase,
			item.Content, nullJSON(item.Data), item.Through))
		return err
	})
	if err != nil {
		return assistant.Item{}, wrap("append item", err)
	}
	return saved, nil
}

func (s *Store) UpdateItem(ctx context.Context, item assistant.Item) (assistant.Item, error) {
	if err := storeutil.Required("cluster", item.Cluster, "session id", item.SessionID, "item id", item.ID); err != nil {
		return assistant.Item{}, err
	}
	item, err := storeutil.ItemFields(item)
	if err != nil {
		return assistant.Item{}, err
	}
	saved, err := scanItem(s.db.QueryRowContext(ctx, `
		UPDATE assistant_items SET status = $4, content = $5, data = $6::jsonb,
			phase = CASE WHEN $7 = '' THEN phase ELSE $7 END, updated_at = now()
		WHERE cluster = $1 AND session_id = $2 AND id = $3
		RETURNING `+itemColumns,
		item.Cluster, item.SessionID, item.ID, item.Status, item.Content, nullJSON(item.Data), string(item.Phase)))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Item{}, fmt.Errorf("item %s: %w", item.ID, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Item{}, fmt.Errorf("update item: %w", err)
	}
	return saved, nil
}

func (s *Store) GetItem(ctx context.Context, cluster, sessionID, id string) (assistant.Item, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID, "item id", id); err != nil {
		return assistant.Item{}, err
	}
	item, err := scanItem(s.db.QueryRowContext(ctx, `
		SELECT `+itemColumns+` FROM assistant_items
		WHERE cluster = $1 AND session_id = $2 AND id = $3`,
		cluster, sessionID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Item{}, fmt.Errorf("item %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Item{}, fmt.Errorf("get item: %w", err)
	}
	return item, nil
}

func listItems(ctx context.Context, q querier, cluster, sessionID string, opts store.ListOptions) ([]assistant.Item, error) {
	limit := store.ClampLimit(opts.Limit)
	if opts.Before > 0 {
		return queryAll(ctx, q, scanItem, `
			SELECT `+itemColumns+` FROM (
				SELECT `+itemColumns+` FROM assistant_items
				WHERE cluster = $1 AND session_id = $2 AND seq < $3
				ORDER BY seq DESC LIMIT $4
			) page ORDER BY seq`, cluster, sessionID, opts.Before, limit)
	}
	return queryAll(ctx, q, scanItem, `
		SELECT `+itemColumns+` FROM assistant_items
		WHERE cluster = $1 AND session_id = $2 AND seq > $3
		ORDER BY seq LIMIT $4`, cluster, sessionID, opts.After, limit)
}

func (s *Store) ListItems(ctx context.Context, cluster, sessionID string, opts store.ListOptions) ([]assistant.Item, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, err
	}
	items, err := listItems(ctx, s.db, cluster, sessionID, opts)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	return items, nil
}

func (s *Store) SessionSnapshot(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, opts store.ListOptions) (assistant.SessionSnapshot, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.SessionSnapshot{}, err
	}
	if err := storeutil.Required("session id", id); err != nil {
		return assistant.SessionSnapshot{}, err
	}
	var snap assistant.SessionSnapshot
	err := s.inTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, func(tx *sql.Tx) error {
		sess, err := scanSessionWithActiveTurn(tx.QueryRowContext(ctx, `
			SELECT `+sessionSelectColumns+` FROM assistant_sessions s
			`+sessionActiveTurnJoin+`
			WHERE `+sOwnerMatch+` AND `+sVisibleTo+` AND s.id = $7`,
			scopeArgs(scope, viewer.System, viewer.User, id)...))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("session %s: %w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}

		var items []assistant.Item
		if opts.After == 0 && opts.Before == 0 {
			limit := store.ClampLimit(opts.Limit)
			items, err = queryAll(ctx, tx, scanItem, `
				SELECT `+itemColumns+` FROM (
					SELECT `+itemColumns+` FROM assistant_items
					WHERE cluster = $1 AND session_id = $2
					ORDER BY seq DESC LIMIT $3
				) page ORDER BY seq`, scope.Cluster, id, limit)
		} else {
			items, err = listItems(ctx, tx, scope.Cluster, id, opts)
		}
		if err != nil {
			return err
		}
		if items == nil {
			items = []assistant.Item{}
		}

		seenTurns := map[string]bool{}
		var turnIDs []string
		if sess.ActiveTurnID != "" {
			seenTurns[sess.ActiveTurnID] = true
			turnIDs = append(turnIDs, sess.ActiveTurnID)
		}
		inProgress := map[string]int{}
		var inProgressIDs []string
		for i := range items {
			if items[i].TurnID != "" && !seenTurns[items[i].TurnID] {
				seenTurns[items[i].TurnID] = true
				turnIDs = append(turnIDs, items[i].TurnID)
			}
			if items[i].Status == assistant.ItemInProgress {
				if _, ok := inProgress[items[i].ID]; !ok {
					inProgress[items[i].ID] = i
					inProgressIDs = append(inProgressIDs, items[i].ID)
				}
			}
		}

		if len(inProgressIDs) > 0 {
			rows, err := tx.QueryContext(ctx, `
				SELECT item_id, data FROM assistant_events
				WHERE cluster = $1 AND session_id = $2 AND type = 'item.delta' AND item_id = ANY($3)
				ORDER BY seq`, scope.Cluster, id, pq.Array(inProgressIDs))
			if err != nil {
				return err
			}
			for rows.Next() {
				var itemID string
				var raw []byte
				if err := rows.Scan(&itemID, &raw); err != nil {
					_ = rows.Close()
					return err
				}
				idx, ok := inProgress[itemID]
				if !ok || len(raw) == 0 {
					continue
				}
				var payload struct {
					Delta string `json:"delta"`
				}
				if json.Unmarshal(raw, &payload) == nil && payload.Delta != "" {
					items[idx].Content += payload.Delta
				}
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		turns := []assistant.Turn{}
		if len(turnIDs) > 0 {
			turns, err = queryAll(ctx, tx, scanTurn, `
				SELECT `+turnColumns+` FROM assistant_turns
				WHERE cluster = $1 AND session_id = $2 AND id = ANY($3)
				ORDER BY created_at, id`, scope.Cluster, id, pq.Array(turnIDs))
			if err != nil {
				return err
			}
			if turns == nil {
				turns = []assistant.Turn{}
			}
		}

		requests, err := queryAll(ctx, tx, scanRequest, `
			SELECT `+requestColumns+` FROM assistant_requests
			WHERE cluster = $1 AND session_id = $2 AND state = 'pending'
			ORDER BY created_at, id`, scope.Cluster, id)
		if err != nil {
			return err
		}
		if requests == nil {
			requests = []assistant.Request{}
		}

		bySeq := map[int64]assistant.Event{}
		if sess.ActiveTurnID != "" {
			activeExt, err := queryAll(ctx, tx, scanEvent, `
				SELECT `+eventColumns+` FROM (
					SELECT DISTINCT ON (type) `+eventColumns+` FROM assistant_events
					WHERE cluster = $1 AND session_id = $2 AND turn_id = $3 AND type LIKE 'x.%'
					ORDER BY type, seq DESC
				) latest ORDER BY seq`, scope.Cluster, id, sess.ActiveTurnID)
			if err != nil {
				return err
			}
			for _, ev := range activeExt {
				bySeq[ev.Seq] = ev
			}
		}
		metaExt, err := queryAll(ctx, tx, scanEvent, `
			SELECT `+eventColumns+` FROM (
				SELECT DISTINCT ON (type) `+eventColumns+` FROM assistant_events
				WHERE cluster = $1 AND session_id = $2 AND type IN ('x.agents.available_commands', 'x.agents.config_options', 'x.agents.context_usage')
				ORDER BY type, seq DESC
			) latest ORDER BY seq`, scope.Cluster, id)
		if err != nil {
			return err
		}
		for _, ev := range metaExt {
			bySeq[ev.Seq] = ev
		}
		if len(turnIDs) > 0 {
			planExt, err := queryAll(ctx, tx, scanEvent, `
				SELECT `+eventColumns+` FROM (
					SELECT DISTINCT ON (turn_id, type, COALESCE(data->>'planId', ''), COALESCE(data->>'planType', '')) `+eventColumns+` FROM assistant_events
					WHERE cluster = $1 AND session_id = $2 AND turn_id = ANY($3)
					  AND type IN ('x.agents.plan', 'x.agents.plan_removed')
					ORDER BY turn_id, type, COALESCE(data->>'planId', ''), COALESCE(data->>'planType', ''), seq DESC
				) latest ORDER BY seq`, scope.Cluster, id, pq.Array(turnIDs))
			if err != nil {
				return err
			}
			for _, ev := range planExt {
				bySeq[ev.Seq] = ev
			}
		}
		var extEvents []assistant.Event
		if len(bySeq) > 0 {
			extEvents = make([]assistant.Event, 0, len(bySeq))
			for _, ev := range bySeq {
				extEvents = append(extEvents, ev)
			}
			sort.Slice(extEvents, func(i, j int) bool { return extEvents[i].Seq < extEvents[j].Seq })
		}

		snap = assistant.SessionSnapshot{
			Session:  sess,
			Items:    items,
			Turns:    turns,
			Requests: requests,
			Events:   extEvents,
			EventSeq: sess.EventSeq,
		}
		return nil
	})
	if err != nil {
		return assistant.SessionSnapshot{}, wrap("session snapshot", err)
	}
	return snap, nil
}

func (s *Store) Transcript(ctx context.Context, cluster, sessionID string) ([]assistant.Item, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, err
	}
	// The compaction row sorts first; everything else is in sequence order.
	items, err := queryAll(ctx, s.db, scanItem, `
		WITH latest AS (
			SELECT seq, through_seq FROM assistant_items
			WHERE cluster = $1 AND session_id = $2 AND type = 'compaction'
			ORDER BY seq DESC LIMIT 1
		)
		SELECT `+itemColumns+` FROM assistant_items
		WHERE cluster = $1 AND session_id = $2
		  AND (NOT EXISTS (SELECT 1 FROM latest)
		       OR seq = (SELECT seq FROM latest)
		       OR seq > (SELECT through_seq FROM latest))
		ORDER BY seq = COALESCE((SELECT seq FROM latest), 0) DESC, seq`, cluster, sessionID)
	if err != nil {
		return nil, fmt.Errorf("read transcript: %w", err)
	}
	return items, nil
}

// Events.

const eventColumns = `cluster, session_id, seq, turn_id, item_id, type, data, created_at`

func scanEvent(row scanner) (assistant.Event, error) {
	var e assistant.Event
	var data []byte
	err := row.Scan(&e.Cluster, &e.SessionID, &e.Seq, &e.TurnID, &e.ItemID, &e.Type, &data, &e.CreatedAt)
	e.Data = data
	e.CreatedAt = e.CreatedAt.UTC()
	return e, err
}

func (s *Store) AppendEvent(ctx context.Context, event assistant.Event) (assistant.Event, error) {
	event, err := storeutil.Event(event)
	if err != nil {
		return assistant.Event{}, err
	}
	watchKey := storeutil.WatchKey(event.Cluster, event.SessionID)
	var saved assistant.Event
	err = s.inTx(ctx, nil, func(tx *sql.Tx) error {
		var seq int64
		err := tx.QueryRowContext(ctx, `
			UPDATE assistant_sessions SET event_seq = event_seq + 1, updated_at = now()
			WHERE cluster = $1 AND id = $2
			RETURNING event_seq`, event.Cluster, event.SessionID).Scan(&seq)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("session %s: %w", event.SessionID, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		switch event.Type {
		case assistant.EventItemUpdated:
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM assistant_events
				WHERE cluster = $1 AND session_id = $2 AND item_id = $3 AND type = 'item.updated'`,
				event.Cluster, event.SessionID, event.ItemID); err != nil {
				return err
			}
		case assistant.EventItemCompleted:
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM assistant_events
				WHERE cluster = $1 AND session_id = $2 AND item_id = $3 AND type IN ('item.delta', 'item.updated')`,
				event.Cluster, event.SessionID, event.ItemID); err != nil {
				return err
			}
		case "x.agents.available_commands", "x.agents.config_options", "x.agents.context_usage":
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM assistant_events
				WHERE cluster = $1 AND session_id = $2 AND type = $3`,
				event.Cluster, event.SessionID, event.Type); err != nil {
				return err
			}
		}
		saved, err = scanEvent(tx.QueryRowContext(ctx, `
			INSERT INTO assistant_events (`+eventColumns+`)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, now())
			RETURNING `+eventColumns,
			event.Cluster, event.SessionID, seq, event.TurnID, event.ItemID, event.Type, nullJSON(event.Data)))
		if err != nil {
			return err
		}
		// NOTIFY inside the transaction is delivered on commit, never before
		// the event is readable.
		_, err = tx.ExecContext(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, watchKey)
		return err
	})
	if err != nil {
		return assistant.Event{}, wrap("append event", err)
	}
	// Wake this replica's watchers directly as well; the notification takes
	// a round trip and the listener may be down.
	s.watchers.Publish(watchKey)
	return saved, nil
}

func (s *Store) ListEvents(ctx context.Context, cluster, sessionID string, after int64, limit int) ([]assistant.Event, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, err
	}
	events, err := queryAll(ctx, s.db, scanEvent, `
		SELECT `+eventColumns+` FROM assistant_events
		WHERE cluster = $1 AND session_id = $2 AND seq > $3
		ORDER BY seq LIMIT $4`, cluster, sessionID, after, store.ClampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	return events, nil
}

// Watch subscribes over the process-wide LISTEN connection, opening it on
// first use. Postgres delivers each notification to every listening
// connection, so an append on one replica wakes watchers on all of them, and
// within a replica the broadcaster fans out: any number of watchers cost one
// connection. While that connection is down the poll wakes everyone instead.
func (s *Store) Watch(_ context.Context, cluster, sessionID string) (<-chan struct{}, func(), error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, nil, err
	}
	s.listenOnce.Do(s.startListener)
	ch, cancel := s.watchers.Subscribe(storeutil.WatchKey(cluster, sessionID))
	return ch, cancel, nil
}

// PublishEphemeral delivers a live-only event (Seq 0) to local subscribers
// immediately and notifies other replicas via pg_notify without writing to any
// table or advancing EventSeq.
func (s *Store) PublishEphemeral(ctx context.Context, event assistant.Event) error {
	if err := storeutil.ValidateEvent(event); err != nil {
		return err
	}
	event.Seq = 0
	if event.CreatedAt.IsZero() {
		event.CreatedAt = storeutil.Now()
	} else {
		event.CreatedAt = storeutil.Truncate(event.CreatedAt)
	}
	event.Data = storeutil.Clone(event.Data)
	raw, err := json.Marshal(ephemeralNotice{Origin: s.instanceID, Event: event})
	if err != nil {
		return fmt.Errorf("encode ephemeral event: %w", err)
	}
	if len(raw) > maxEphemeralNotifyBytes {
		return fmt.Errorf("%w: ephemeral event payload %d exceeds %d bytes", store.ErrInvalid, len(raw), maxEphemeralNotifyBytes)
	}
	s.ephemeral.Publish(storeutil.WatchKey(event.Cluster, event.SessionID), event)
	if _, err := s.db.ExecContext(ctx, `SELECT pg_notify($1, $2)`, EphemeralNotifyChannel, string(raw)); err != nil {
		return fmt.Errorf("notify ephemeral event: %w", err)
	}
	return nil
}

// WatchEphemeral subscribes to live-only events for one session, opening the
// process-wide LISTEN connection on first use.
func (s *Store) WatchEphemeral(_ context.Context, cluster, sessionID string) (<-chan assistant.Event, func(), error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, nil, err
	}
	s.listenOnce.Do(s.startListener)
	ch, cancel := s.ephemeral.Subscribe(storeutil.WatchKey(cluster, sessionID))
	return ch, cancel, nil
}

// PublishPresence enqueues an ephemeral presence payload for asynchronous
// broadcast over PresenceNotifyChannel. Payloads exceeding
// maxEphemeralNotifyBytes, containing NUL bytes, or arriving when the bounded
// queue is full are dropped so callers and the primary DB pool are never blocked.
func (s *Store) PublishPresence(_ context.Context, _, payload string) {
	if s == nil || s.db == nil || payload == "" || len(payload) > maxEphemeralNotifyBytes || strings.IndexByte(payload, 0) >= 0 {
		return
	}
	select {
	case <-s.stop:
		return
	default:
	}
	s.presenceNotifyOnce.Do(s.startPresenceNotify)
	if s.presenceNotifyCh == nil {
		return
	}
	select {
	case <-s.stop:
		return
	case s.presenceNotifyCh <- payload:
	default:
		klog.V(4).InfoS("assistant presence notify queue full; dropping payload")
	}
}

func (s *Store) startPresenceNotify() {
	select {
	case <-s.stop:
		return
	default:
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan string, presenceNotifyQueueSize)
	s.presenceNotifyStop = cancel
	s.presenceNotifyCh = ch
	s.presenceNotifyWG.Add(presenceNotifyWorkers)
	for range presenceNotifyWorkers {
		go s.presenceNotifyWorker(ctx, ch)
	}
}

func (s *Store) presenceNotifyWorker(ctx context.Context, ch <-chan string) {
	defer s.presenceNotifyWG.Done()
	for {
		select {
		case <-s.stop:
			return
		case payload := <-ch:
			select {
			case <-s.stop:
				return
			default:
			}
			notifyCtx, cancel := context.WithTimeout(ctx, presenceNotifyTimeout)
			_, err := s.db.ExecContext(notifyCtx, `SELECT pg_notify($1, $2)`, PresenceNotifyChannel, payload)
			cancel()
			if err != nil {
				klog.V(4).InfoS("assistant presence notify failed", "err", err)
			}
		}
	}
}

// SubscribePresence registers fn for cross-replica PresenceNotifyChannel
// payloads, opening the process-wide LISTEN connection on first use.
func (s *Store) SubscribePresence(fn func(payload string)) func() {
	if s == nil || fn == nil {
		return func() {}
	}
	s.listenOnce.Do(s.startListener)
	s.presenceMu.Lock()
	if s.presenceSubs == nil {
		s.presenceSubs = map[uint64]func(string){}
	}
	s.presenceNext++
	id := s.presenceNext
	s.presenceSubs[id] = fn
	s.presenceMu.Unlock()
	return func() {
		s.presenceMu.Lock()
		delete(s.presenceSubs, id)
		s.presenceMu.Unlock()
	}
}

// PresenceBus returns a presence.Bus backed by Postgres LISTEN/NOTIFY on
// PresenceNotifyChannel.
func (s *Store) PresenceBus() presence.Bus {
	if s == nil {
		return nil
	}
	return presenceBus{store: s}
}

type presenceBus struct {
	store *Store
}

func (b presenceBus) Publish(ctx context.Context, cluster, payload string) {
	b.store.PublishPresence(ctx, cluster, payload)
}

func (b presenceBus) Subscribe(fn func(payload string)) func() {
	return b.store.SubscribePresence(fn)
}

func (s *Store) dispatchPresence(payload string) {
	s.presenceMu.RLock()
	if len(s.presenceSubs) == 0 {
		s.presenceMu.RUnlock()
		return
	}
	fns := make([]func(string), 0, len(s.presenceSubs))
	for _, fn := range s.presenceSubs {
		fns = append(fns, fn)
	}
	s.presenceMu.RUnlock()
	for _, fn := range fns {
		fn(payload)
	}
}

func (s *Store) startListener() {
	select {
	case <-s.stop:
		return
	default:
	}
	logger := klog.Background().WithName("assistant-store")
	listener := pq.NewListener(s.dsn, 2*time.Second, time.Minute, func(event pq.ListenerEventType, err error) {
		switch event {
		case pq.ListenerEventConnected, pq.ListenerEventReconnected:
			s.listening.Store(true)
		case pq.ListenerEventDisconnected, pq.ListenerEventConnectionAttemptFailed:
			s.listening.Store(false)
		}
		if err != nil {
			logger.Error(err, "Journal listener connection changed", "event", event)
		}
	})
	s.listener = listener
	go s.consume(listener)
	for _, channel := range []string{NotifyChannel, TurnsNotifyChannel, EphemeralNotifyChannel, PresenceNotifyChannel} {
		go s.listen(listener, channel, logger)
	}
}

// listen subscribes the listener to channel. lib/pq subscribes again by
// itself after a reconnect; it fails only when the server refused the
// LISTEN, which is tried again with backoff until it takes or the store
// closes. Until then journal watchers are woken by the poll, and turn
// watchers get a Resync once it takes, since they heard nothing meanwhile.
func (s *Store) listen(listener *pq.Listener, channel string, logger klog.Logger) {
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		err := listener.Listen(channel)
		if err == nil || errors.Is(err, pq.ErrChannelAlreadyOpen) {
			if channel == NotifyChannel {
				s.eventsListening.Store(true)
				s.watchers.PublishAll()
			}
			if attempt > 1 && channel == TurnsNotifyChannel {
				s.turnFeed.PublishResync()
			}
			return
		}
		logger.Error(err, "The server refused to LISTEN; trying again", "channel", channel, "in", backoff)
		select {
		case <-s.stop:
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, time.Minute)
	}
}

// consume turns notifications into wake-ups until the listener closes. lib/pq
// signals a reconnect with a nil notification: whatever was announced while
// the connection was down is gone, so every watcher re-reads.
func (s *Store) consume(listener *pq.Listener) {
	for notification := range listener.NotificationChannel() {
		switch {
		case notification == nil:
			s.watchers.PublishAll()
			s.turnFeed.PublishResync()
		case notification.Channel == TurnsNotifyChannel:
			var n turnNotice
			if err := json.Unmarshal([]byte(notification.Extra), &n); err != nil {
				s.turnFeed.PublishResync()
				continue
			}
			s.turnFeed.Publish(store.TurnChange{Cluster: n.Cluster, TurnID: n.ID, SessionID: n.Session, ClientRequestID: n.Request, Status: assistant.TurnStatus(n.Status)})
		case notification.Channel == EphemeralNotifyChannel:
			var n ephemeralNotice
			if err := json.Unmarshal([]byte(notification.Extra), &n); err != nil {
				continue
			}
			if n.Origin == s.instanceID {
				continue
			}
			n.Event.Seq = 0
			s.ephemeral.Publish(storeutil.WatchKey(n.Event.Cluster, n.Event.SessionID), n.Event)
		case notification.Channel == PresenceNotifyChannel:
			s.dispatchPresence(notification.Extra)
		default:
			s.watchers.Publish(notification.Extra)
		}
	}
}

// turnNotice is the payload of a TurnsNotifyChannel notification.
type turnNotice struct {
	Cluster string `json:"cluster"`
	ID      string `json:"id"`
	Session string `json:"session"`
	Request string `json:"request"`
	Status  string `json:"status"`
}

// ephemeralNotice is the payload of an EphemeralNotifyChannel notification.
// Origin lets the publishing replica drop its own echo after publishing locally.
type ephemeralNotice struct {
	Origin string          `json:"origin"`
	Event  assistant.Event `json:"event"`
}

// WatchTurns subscribes to the turn changes every replica writes, over the
// process-wide LISTEN connection, opening it on first use. A lost
// connection is a Resync once it is back.
func (s *Store) WatchTurns(context.Context) (<-chan store.TurnChange, func(), error) {
	s.listenOnce.Do(s.startListener)
	ch, cancel := s.turnFeed.Subscribe()
	return ch, cancel, nil
}

// poll wakes every watcher on each tick while the listener is not
// connected, so a lost connection delays a reader by at most one interval.
func (s *Store) poll(interval time.Duration) {
	defer close(s.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			if !s.listening.Load() || !s.eventsListening.Load() {
				s.watchers.PublishAll()
			}
		}
	}
}

// Tool calls.

const toolCallColumns = `cluster, turn_id, call_id, tool, effect, args, args_digest, state, attempts, result, error,
	duration_ms, created_at, settled_at`

func scanToolCall(row scanner) (assistant.ToolCall, error) {
	var c assistant.ToolCall
	var args []byte
	var settledAt sql.NullTime
	err := row.Scan(&c.Cluster, &c.TurnID, &c.CallID, &c.Tool, &c.Effect, &args, &c.ArgsDigest, &c.State,
		&c.Attempts, &c.Result, &c.Error, &c.DurationMS, &c.CreatedAt, &settledAt)
	c.Args = args
	c.CreatedAt, c.SettledAt = c.CreatedAt.UTC(), timeOf(settledAt)
	return c, err
}

func (s *Store) BeginToolCall(ctx context.Context, call assistant.ToolCall) (assistant.ToolCall, bool, error) {
	call, err := storeutil.BeginToolCall(call)
	if err != nil {
		return assistant.ToolCall{}, false, err
	}
	var saved assistant.ToolCall
	var dispatch bool
	err = s.inTx(ctx, nil, func(tx *sql.Tx) error {
		inserted, err := scanToolCall(tx.QueryRowContext(ctx, `
			INSERT INTO assistant_tool_calls (`+toolCallColumns+`)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, '', '', 0, now(), NULL)
			ON CONFLICT (cluster, turn_id, call_id) DO NOTHING
			RETURNING `+toolCallColumns,
			call.Cluster, call.TurnID, call.CallID, call.Tool, call.Effect, string(call.Args), call.ArgsDigest,
			call.State, call.Attempts))
		if code, _ := pgCode(err); code == foreignKeyViolation {
			return fmt.Errorf("turn %s: %w", call.TurnID, store.ErrNotFound)
		}
		if err == nil {
			saved, dispatch = inserted, true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		existing, err := scanToolCall(tx.QueryRowContext(ctx, `
			SELECT `+toolCallColumns+` FROM assistant_tool_calls
			WHERE cluster = $1 AND turn_id = $2 AND call_id = $3 FOR UPDATE`, call.Cluster, call.TurnID, call.CallID))
		if err != nil {
			return err
		}
		switch {
		case existing.Tool != call.Tool || existing.ArgsDigest != call.ArgsDigest || existing.Effect != call.Effect:
			return fmt.Errorf("call %s recorded as %s (%s): %w", call.CallID, existing.Tool, existing.ArgsDigest, store.ErrToolCallConflict)
		case existing.State.Settled():
			saved = existing
			return nil
		case existing.Effect != assistant.ToolRead:
			return fmt.Errorf("%s call %s: %w", existing.Tool, call.CallID, store.ErrToolCallIncomplete)
		}
		saved, err = scanToolCall(tx.QueryRowContext(ctx, `
			UPDATE assistant_tool_calls SET attempts = attempts + 1
			WHERE cluster = $1 AND turn_id = $2 AND call_id = $3
			RETURNING `+toolCallColumns, call.Cluster, call.TurnID, call.CallID))
		dispatch = err == nil
		return err
	})
	if err != nil {
		return assistant.ToolCall{}, false, wrap("begin tool call", err)
	}
	return saved, dispatch, nil
}

func (s *Store) FinishToolCall(ctx context.Context, call assistant.ToolCall) (assistant.ToolCall, error) {
	call, err := storeutil.FinishToolCall(call)
	if err != nil {
		return assistant.ToolCall{}, err
	}
	var saved assistant.ToolCall
	err = s.inTx(ctx, nil, func(tx *sql.Tx) error {
		existing, err := scanToolCall(tx.QueryRowContext(ctx, `
			SELECT `+toolCallColumns+` FROM assistant_tool_calls
			WHERE cluster = $1 AND turn_id = $2 AND call_id = $3 FOR UPDATE`, call.Cluster, call.TurnID, call.CallID))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("tool call %s: %w", call.CallID, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		if existing.ArgsDigest != call.ArgsDigest {
			return fmt.Errorf("call %s settled with digest %s, begun with %s: %w", call.CallID, call.ArgsDigest, existing.ArgsDigest, store.ErrToolCallConflict)
		}
		if existing.State.Settled() {
			saved = existing
			return nil
		}
		saved, err = scanToolCall(tx.QueryRowContext(ctx, `
			UPDATE assistant_tool_calls SET state = $4, result = $5, error = $6, duration_ms = $7, settled_at = now()
			WHERE cluster = $1 AND turn_id = $2 AND call_id = $3
			RETURNING `+toolCallColumns,
			call.Cluster, call.TurnID, call.CallID, call.State, call.Result, call.Error, call.DurationMS))
		return err
	})
	if err != nil {
		return assistant.ToolCall{}, wrap("finish tool call", err)
	}
	return saved, nil
}

func (s *Store) GetToolCall(ctx context.Context, cluster, turnID, callID string) (assistant.ToolCall, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "call id", callID); err != nil {
		return assistant.ToolCall{}, err
	}
	call, err := scanToolCall(s.db.QueryRowContext(ctx, `
		SELECT `+toolCallColumns+` FROM assistant_tool_calls
		WHERE cluster = $1 AND turn_id = $2 AND call_id = $3`, cluster, turnID, callID))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.ToolCall{}, fmt.Errorf("tool call %s: %w", callID, store.ErrNotFound)
	}
	if err != nil {
		return assistant.ToolCall{}, fmt.Errorf("get tool call: %w", err)
	}
	return call, nil
}

// Requests.

const requestColumns = `cluster, owner_kind, owner_name, owner_uid, id, session_id, turn_id, kind, call_id, prompt,
	payload, state, response, resolved_by, created_at, resolved_at`

func scanRequest(row scanner) (assistant.Request, error) {
	var r assistant.Request
	var payload, response []byte
	var resolvedAt sql.NullTime
	err := row.Scan(&r.Scope.Cluster, &r.Scope.OwnerKind, &r.Scope.Owner, &r.Scope.OwnerUID, &r.ID, &r.SessionID,
		&r.TurnID, &r.Kind, &r.CallID, &r.Prompt, &payload, &r.State, &response, &r.ResolvedBy, &r.CreatedAt, &resolvedAt)
	r.Payload, r.Response = payload, response
	r.CreatedAt, r.ResolvedAt = r.CreatedAt.UTC(), timeOf(resolvedAt)
	return r, err
}

func (s *Store) CreateRequest(ctx context.Context, request assistant.Request) (assistant.Request, error) {
	request, err := storeutil.Request(request)
	if err != nil {
		return assistant.Request{}, err
	}
	// The insert selects from the session so a request can only be made in
	// a session of the same scope.
	saved, err := scanRequest(s.db.QueryRowContext(ctx, `
		INSERT INTO assistant_requests (`+requestColumns+`)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, NULL, '', now(), NULL
		FROM assistant_sessions WHERE `+ownerMatch+` AND id = $6
		RETURNING `+requestColumns,
		scopeArgs(request.Scope, request.ID, request.SessionID, request.TurnID, request.Kind, request.CallID,
			request.Prompt, nullJSON(request.Payload), request.State)...))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Request{}, fmt.Errorf("session %s: %w", request.SessionID, store.ErrNotFound)
	}
	if code, _ := pgCode(err); code == uniqueViolation {
		return assistant.Request{}, fmt.Errorf("request %s: %w", request.ID, store.ErrExists)
	}
	if err != nil {
		return assistant.Request{}, fmt.Errorf("create request: %w", err)
	}
	return saved, nil
}

func (s *Store) GetRequest(ctx context.Context, scope assistant.Scope, id string) (assistant.Request, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Request{}, err
	}
	request, err := scanRequest(s.db.QueryRowContext(ctx, `
		SELECT `+requestColumns+` FROM assistant_requests WHERE `+ownerMatch+` AND id = $5`, scopeArgs(scope, id)...))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Request{}, fmt.Errorf("request %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Request{}, fmt.Errorf("get request: %w", err)
	}
	return request, nil
}

func (s *Store) ResolveRequest(ctx context.Context, scope assistant.Scope, id string, resolution store.Resolution) (assistant.Request, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Request{}, err
	}
	resolution, err := storeutil.Resolution(resolution)
	if err != nil {
		return assistant.Request{}, err
	}
	request, err := scanRequest(s.db.QueryRowContext(ctx, `
		UPDATE assistant_requests SET state = $6, response = $7::jsonb, resolved_by = $8, resolved_at = now()
		WHERE `+ownerMatch+` AND id = $5 AND state = 'pending'
		RETURNING `+requestColumns,
		scopeArgs(scope, id, resolution.State, nullJSON(resolution.Response), resolution.ResolvedBy)...))
	if errors.Is(err, sql.ErrNoRows) {
		current, err := s.GetRequest(ctx, scope, id)
		if err != nil {
			return assistant.Request{}, err
		}
		return assistant.Request{}, fmt.Errorf("request %s is %s: %w", id, current.State, store.ErrAlreadyResolved)
	}
	if err != nil {
		return assistant.Request{}, fmt.Errorf("resolve request: %w", err)
	}
	return request, nil
}

func (s *Store) ListRequests(ctx context.Context, scope assistant.Scope, filter store.RequestFilter) ([]assistant.Request, error) {
	if err := storeutil.Scope(scope); err != nil {
		return nil, err
	}
	requests, err := queryAll(ctx, s.db, scanRequest, `
		SELECT `+requestColumns+` FROM assistant_requests
		WHERE `+ownerMatch+` AND ($5 = '' OR session_id = $5) AND ($6 = '' OR state = $6)
		ORDER BY created_at, id`, scopeArgs(scope, filter.SessionID, string(filter.State))...)
	if err != nil {
		return nil, fmt.Errorf("list requests: %w", err)
	}
	return requests, nil
}

// Attachments.

const attachmentColumns = `cluster, owner_kind, owner_name, owner_uid, id, created_by, media_type, size, sha256,
	blob_ref, session_id, turn_id, expires_at, created_at, filename`

func scanAttachment(row scanner) (assistant.Attachment, error) {
	var a assistant.Attachment
	var expiresAt sql.NullTime
	err := row.Scan(&a.Scope.Cluster, &a.Scope.OwnerKind, &a.Scope.Owner, &a.Scope.OwnerUID, &a.ID, &a.CreatedBy,
		&a.MediaType, &a.Size, &a.SHA256, &a.BlobRef, &a.SessionID, &a.TurnID, &expiresAt, &a.CreatedAt, &a.Filename)
	a.ExpiresAt, a.CreatedAt = timeOf(expiresAt), a.CreatedAt.UTC()
	return a, err
}

func (s *Store) PutAttachment(ctx context.Context, attachment assistant.Attachment) (assistant.Attachment, error) {
	attachment, err := storeutil.Attachment(attachment)
	if err != nil {
		return assistant.Attachment{}, err
	}
	saved, err := scanAttachment(s.db.QueryRowContext(ctx, `
		INSERT INTO assistant_attachments (`+attachmentColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, '', '', $11, now(), $12)
		RETURNING `+attachmentColumns,
		scopeArgs(attachment.Scope, attachment.ID, attachment.CreatedBy, attachment.MediaType, attachment.Size,
			attachment.SHA256, attachment.BlobRef, nullTime(attachment.ExpiresAt), attachment.Filename)...))
	if code, _ := pgCode(err); code == uniqueViolation {
		return assistant.Attachment{}, fmt.Errorf("attachment %s: %w", attachment.ID, store.ErrExists)
	}
	if err != nil {
		return assistant.Attachment{}, fmt.Errorf("put attachment: %w", err)
	}
	return saved, nil
}

func (s *Store) GetAttachment(ctx context.Context, scope assistant.Scope, id string) (assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Attachment{}, err
	}
	attachment, err := scanAttachment(s.db.QueryRowContext(ctx, `
		SELECT `+attachmentColumns+` FROM assistant_attachments WHERE `+ownerMatch+` AND id = $5`, scopeArgs(scope, id)...))
	if errors.Is(err, sql.ErrNoRows) {
		return assistant.Attachment{}, fmt.Errorf("attachment %s: %w", id, store.ErrNotFound)
	}
	if err != nil {
		return assistant.Attachment{}, fmt.Errorf("get attachment: %w", err)
	}
	return attachment, nil
}

func (s *Store) BindAttachment(ctx context.Context, scope assistant.Scope, id, sessionID, turnID string) (assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Attachment{}, err
	}
	if err := storeutil.Required("attachment id", id, "session id", sessionID); err != nil {
		return assistant.Attachment{}, err
	}
	var saved assistant.Attachment
	err := s.inTx(ctx, nil, func(tx *sql.Tx) error {
		attachment, err := scanAttachment(tx.QueryRowContext(ctx, `
			SELECT `+attachmentColumns+` FROM assistant_attachments WHERE `+ownerMatch+` AND id = $5 FOR UPDATE`,
			scopeArgs(scope, id)...))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("attachment %s: %w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM assistant_sessions WHERE `+ownerMatch+` AND id = $5)`,
			scopeArgs(scope, sessionID)...).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("session %s: %w", sessionID, store.ErrNotFound)
		}
		if attachment.SessionID != "" {
			if attachment.SessionID != sessionID {
				return fmt.Errorf("attachment %s is bound to another session: %w", id, store.ErrConflict)
			}
			saved = attachment
			return nil
		}
		saved, err = scanAttachment(tx.QueryRowContext(ctx, `
			UPDATE assistant_attachments SET session_id = $6, turn_id = $7, expires_at = NULL
			WHERE `+ownerMatch+` AND id = $5
			RETURNING `+attachmentColumns, scopeArgs(scope, id, sessionID, turnID)...))
		return err
	})
	if err != nil {
		return assistant.Attachment{}, wrap("bind attachment", err)
	}
	return saved, nil
}

func (s *Store) ListAttachments(ctx context.Context, scope assistant.Scope, filter store.AttachmentFilter) ([]assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return nil, err
	}
	attachments, err := queryAll(ctx, s.db, scanAttachment, `
		SELECT `+attachmentColumns+` FROM assistant_attachments
		WHERE `+ownerMatch+`
		  AND ($5 = '' OR created_by = $5)
		  AND CASE
		        WHEN $6 <> '' THEN session_id = $6 OR ($7 AND session_id = '')
		        WHEN $7 THEN session_id = ''
		        ELSE true
		      END
		ORDER BY created_at, id`, scopeArgs(scope, filter.CreatedBy, filter.SessionID, filter.Drafts)...)
	if err != nil {
		return nil, fmt.Errorf("list attachments: %w", err)
	}
	return attachments, nil
}

func (s *Store) DeleteAttachment(ctx context.Context, scope assistant.Scope, id string) (assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Attachment{}, err
	}
	var deleted assistant.Attachment
	err := s.inTx(ctx, nil, func(tx *sql.Tx) error {
		attachment, err := scanAttachment(tx.QueryRowContext(ctx, `
			SELECT `+attachmentColumns+` FROM assistant_attachments WHERE `+ownerMatch+` AND id = $5 FOR UPDATE`,
			scopeArgs(scope, id)...))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("attachment %s: %w", id, store.ErrNotFound)
		}
		if err != nil {
			return err
		}
		if attachment.SessionID != "" {
			return fmt.Errorf("attachment %s is bound to a session: %w", id, store.ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM assistant_attachments WHERE `+ownerMatch+` AND id = $5`, scopeArgs(scope, id)...); err != nil {
			return err
		}
		deleted = attachment
		return nil
	})
	if err != nil {
		return assistant.Attachment{}, wrap("delete attachment", err)
	}
	return deleted, nil
}

func (s *Store) DeleteExpiredAttachments(ctx context.Context, limit int) ([]assistant.Attachment, error) {
	attachments, err := queryAll(ctx, s.db, scanAttachment, `
		DELETE FROM assistant_attachments
		WHERE (cluster, id) IN (
			SELECT a.cluster, a.id FROM assistant_attachments a
			WHERE (a.expires_at IS NOT NULL AND a.expires_at <= now())
			   OR (a.session_id <> '' AND NOT EXISTS (
					SELECT 1 FROM assistant_sessions s WHERE s.cluster = a.cluster AND s.id = a.session_id))
			ORDER BY a.created_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+attachmentColumns, store.ClampLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("delete expired attachments: %w", err)
	}
	return attachments, nil
}

// wrap adds context to a database error and passes the store's own errors
// through untouched.
func wrap(op string, err error) error {
	for _, sentinel := range []error{
		store.ErrInvalid, store.ErrNotFound, store.ErrExists, store.ErrConflict,
		store.ErrToolCallConflict, store.ErrToolCallIncomplete,
	} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}
