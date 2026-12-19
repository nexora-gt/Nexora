package auth

import (
	"context"
	"time"
)

// SessionInfo describes an active browser session for account settings.
type SessionInfo struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	UserAgent  string    `json:"userAgent"`
	IPAddress  string    `json:"ipAddress"`
	Current    bool      `json:"current"`
}

// ListSessions lists unexpired sessions for an actor.
func (s *Service) ListSessions(ctx context.Context, actorID, currentSessionID string) ([]SessionInfo, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, created_at, last_seen_at, expires_at, user_agent, ip_address
		FROM sessions
		WHERE actor_id = $1 AND expires_at > now()
		ORDER BY last_seen_at DESC, created_at DESC`, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var info SessionInfo
		if err := rows.Scan(&info.ID, &info.CreatedAt, &info.LastSeenAt, &info.ExpiresAt, &info.UserAgent, &info.IPAddress); err != nil {
			return nil, err
		}
		info.Current = currentSessionID != "" && info.ID == currentSessionID
		out = append(out, info)
	}
	return out, rows.Err()
}

// RevokeSession deletes one session belonging to the actor.
func (s *Service) RevokeSession(ctx context.Context, actorID, sessionID string) error {
	tag, err := s.db.Pool.Exec(ctx, `DELETE FROM sessions WHERE id::text = $1 AND actor_id = $2`, sessionID, actorID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSessionNotFound
	}
	return nil
}

// RevokeOtherSessions deletes all sessions for the actor except keepSessionID.
func (s *Service) RevokeOtherSessions(ctx context.Context, actorID, keepSessionID string) (int64, error) {
	tag, err := s.db.Pool.Exec(ctx, `
		DELETE FROM sessions WHERE actor_id = $1 AND ($2 = '' OR id::text <> $2)`, actorID, keepSessionID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
