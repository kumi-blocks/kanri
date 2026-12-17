// Package audit records who changed what in Kanri, in the transaction of the change.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
)

const (
	ActorTypeUser   = "user"
	ActorTypeApp    = "app"
	ActorTypeSystem = "system"
)

// Actor is the verified caller of a change, or the system for the workers.
type Actor struct {
	Subject  string
	ClientID string
	TenantID ids.UUID
	MFA      bool
}

var System = Actor{Subject: ActorTypeSystem}

func (a Actor) ReadType() string {
	switch {
	case a.Subject == ActorTypeSystem && a.ClientID == "":
		return ActorTypeSystem
	case a.Subject == "" || a.Subject == a.ClientID:
		return ActorTypeApp
	default:
		return ActorTypeUser
	}
}

func (a Actor) ReadID() string {
	if a.Subject != "" {
		return a.Subject
	}
	return a.ClientID
}

type Entry struct {
	Actor      Actor
	Action     string
	TargetType string
	TargetID   string
	Reason     string
	Version    int64
	Details    map[string]any
	At         time.Time
}

const insertEntry = `INSERT INTO audit_log (id, occurred_at, actor_subject, actor_client_id, actor_tenant_id, action, target_type,
    target_id, reason, version, details)
VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, $7, $8, NULLIF($9, ''), NULLIF($10, 0), $11)`

type Log struct{}

func (Log) Record(ctx context.Context, e Entry) error {
	tx, err := pgtx.ReadTx(ctx)
	if err != nil {
		return err
	}
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("audit: encode details: %w", err)
	}
	var tenantID *ids.UUID
	if !e.Actor.TenantID.IsNil() {
		tenantID = &e.Actor.TenantID
	}
	if _, err := tx.Exec(ctx, insertEntry, ids.NewV7(), e.At, e.Actor.ReadID(), e.Actor.ClientID, tenantID, e.Action, e.TargetType,
		e.TargetID, e.Reason, e.Version, raw); err != nil {
		return fmt.Errorf("audit: record %s: %w", e.Action, err)
	}
	return nil
}
