package storage

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Execer is satisfied by both pgxpool.Pool and pgx.Tx.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// AuditEntry describes one administrative or security-relevant action.
type AuditEntry struct {
	ActorURI   string
	Action     string
	TargetType string
	TargetID   string
	Metadata   map[string]any
	IPAddress  string
}

// Audit writes an audit log row using the supplied pool or transaction.
func Audit(ctx context.Context, q Execer, entry AuditEntry) error {
	metadata := entry.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode audit metadata: %w", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("generate audit id: %w", err)
	}
	_, err = q.Exec(ctx, `
		INSERT INTO audit_logs (id, actor_uri, action, target_type, target_id, metadata, ip_address)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)`,
		id.String(), entry.ActorURI, entry.Action, entry.TargetType, entry.TargetID, string(encoded), entry.IPAddress,
	)
	if err != nil {
		return fmt.Errorf("insert audit log: %w", err)
	}
	return nil
}
