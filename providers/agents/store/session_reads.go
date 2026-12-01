// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func sessionReadKey(scope Scope, sessionID, actorID string) string {
	return sessionKey(scope, sessionID) + "|" + actorID
}

// SetSessionReadAt records the caller's latest read timestamp for a session,
// never moving backwards.
func (m *MemoryStore) SetSessionReadAt(_ context.Context, scope Scope, sessionID, actorID string, at time.Time) error {
	scope = m.normalizeScope(scope)
	if err := scope.withAgent(); err != nil {
		return err
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(actorID) == "" {
		return fmt.Errorf("sessionID and actorID are required")
	}
	at = at.UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	scope = m.normalizeScopeLocked(scope)
	key := sessionReadKey(scope, sessionID, actorID)
	if prev, ok := m.sessionReads[key]; ok && prev.After(at) {
		return nil
	}
	m.sessionReads[key] = at
	return nil
}

// ListSessionReadAt returns a map of sessionID -> lastReadAt for one caller in
// one agent scope.
func (m *MemoryStore) ListSessionReadAt(_ context.Context, scope Scope, actorID string) (map[string]time.Time, error) {
	scope = m.normalizeScope(scope)
	if err := scope.withAgent(); err != nil {
		return nil, err
	}
	out := make(map[string]time.Time)
	if strings.TrimSpace(actorID) == "" {
		return out, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	scope = m.normalizeScopeLocked(scope)
	prefix := sessionKey(scope, "")
	suffix := "|" + actorID
	for k, v := range m.sessionReads {
		if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, suffix) {
			sessionID := strings.TrimSuffix(strings.TrimPrefix(k, prefix), suffix)
			out[sessionID] = v
		}
	}
	return out, nil
}

// SetSessionReadAt records the caller's latest read timestamp for a session,
// advancing monotonically.
func (p *PostgresStore) SetSessionReadAt(ctx context.Context, scope Scope, sessionID, actorID string, at time.Time) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(actorID) == "" {
		return fmt.Errorf("sessionID and actorID are required")
	}
	mutation, err := p.beginScopedMutation(ctx, scope)
	if err != nil {
		return err
	}
	defer mutation.rollback()
	scope = mutation.scope
	if err := scope.withAgent(); err != nil {
		return err
	}
	_, err = mutation.executor.ExecContext(ctx, `
		INSERT INTO agents_session_reads (org_uuid, workspace_uuid, agent_name, session_id, actor_id, last_read_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (org_uuid, workspace_uuid, agent_name, session_id, actor_id)
		DO UPDATE SET last_read_at = GREATEST(agents_session_reads.last_read_at, EXCLUDED.last_read_at)`,
		scope.OrgUUID, scope.WorkspaceUUID, scope.AgentName, sessionID, actorID, at.UTC())
	if err != nil {
		return err
	}
	return mutation.commit()
}

// ListSessionReadAt returns a map of sessionID -> lastReadAt for one caller in
// one agent scope.
func (p *PostgresStore) ListSessionReadAt(ctx context.Context, scope Scope, actorID string) (map[string]time.Time, error) {
	scope = p.normalizeScope(ctx, scope)
	if err := scope.withAgent(); err != nil {
		return nil, err
	}
	out := make(map[string]time.Time)
	if strings.TrimSpace(actorID) == "" {
		return out, nil
	}
	rows, err := p.db.QueryContext(ctx, `
		SELECT session_id, last_read_at
		FROM agents_session_reads
		WHERE org_uuid=$1 AND workspace_uuid=$2 AND agent_name=$3 AND actor_id=$4`,
		scope.OrgUUID, scope.WorkspaceUUID, scope.AgentName, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sessionID string
		var at time.Time
		if err := rows.Scan(&sessionID, &at); err != nil {
			return nil, err
		}
		out[sessionID] = at.UTC()
	}
	return out, rows.Err()
}
