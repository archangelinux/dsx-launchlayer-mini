package store

import (
	"context"
	"encoding/json"
)

// one mutating request, recorded after it completed
type AuditEntry struct {
	ID        string
	OrgID     string
	Method    string
	Path      string
	Tool      string // MCP tool name when the caller was the agent, else empty
	RequestID string
	Status    int
	Body      json.RawMessage
}

type AuditStore interface {
	WriteAudit(ctx context.Context, e AuditEntry) error
}

func (p *Postgres) WriteAudit(ctx context.Context, e AuditEntry) error {
	var body any
	if len(e.Body) > 0 && json.Valid(e.Body) {
		body = e.Body
	}
	_, err := p.pool.Exec(ctx, `insert into audit_log (id, org_id, method, path, tool, request_id, status, body)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`,
		e.ID, e.OrgID, e.Method, e.Path, e.Tool, e.RequestID, e.Status, body)
	return err
}
