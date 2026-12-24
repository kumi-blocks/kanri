// Package audit records who changed what in Kanri as a kanri.audit.recorded.v1 fact, written in the outbox in the
// transaction of the change and read by Kiroku (ADR 23).
package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/auditfact"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-store/go/outbox"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
)

const (
	Product = "kanri"

	ActorTypeUser   = "user"
	ActorTypeApp    = "app"
	ActorTypeSystem = "system"
)

// Actor is the verified caller of a change, or the system for the workers. Name is the display name from the name
// claim: it goes only in the erasable actor label, never in the signed details, and never to a customer when the actor is
// an operator (ADR 27).
type Actor struct {
	Subject  string
	ClientID string
	TenantID ids.UUID
	// Caller is the kind of caller Kagi signed in the token; the workers have none.
	Caller auth.Caller
	Name   string
	MFA    bool
}

var System = Actor{Subject: ActorTypeSystem}

func (a Actor) ReadType() string {
	switch {
	case a.Subject == ActorTypeSystem && a.ClientID == "":
		return ActorTypeSystem
	case a.Caller.IsPerson():
		return ActorTypeUser
	default:
		return ActorTypeApp
	}
}

func (a Actor) ReadID() string {
	if a.Subject != "" {
		return a.Subject
	}
	return a.ClientID
}

// ReadLabel answers the display name of a person or app; the system has none.
func (a Actor) ReadLabel() string {
	if a.ReadType() == ActorTypeSystem {
		return ""
	}
	return a.Name
}

// BuildEventActor is the actor of the ce_actorid and ce_actortype headers; the workers act as the kanri job.
func (a Actor) BuildEventActor() cloudevent.Actor {
	switch a.ReadType() {
	case ActorTypeSystem:
		return cloudevent.Actor{ID: Product, Type: cloudevent.ActorSystem}
	case ActorTypeApp:
		return cloudevent.Actor{ID: a.ReadID(), Type: cloudevent.ActorApp}
	default:
		return cloudevent.Actor{ID: a.ReadID(), Type: cloudevent.ActorUser}
	}
}

// Entry is one change. TenantID is the tenant it was made on, nil when there is none.
type Entry struct {
	Actor      Actor
	TenantID   ids.UUID
	Action     string
	TargetType string
	TargetID   string
	Reason     string
	ApprovedBy string
	Version    int64
	Details    map[string]any
	At         time.Time
	// OfPlatform also puts in the platform trail an act that no operator made, as a customer that downloads its license.
	OfPlatform bool
}

// Log writes the facts; Platform is the tenant of the Kumi operators and the trail of what has no target tenant.
type Log struct {
	Platform ids.UUID
}

// Record writes one fact per trail in the transaction of the change. What an operator does to a tenant goes to that
// tenant's trail and to the platform's, so what Kumi keeps about itself does not hang on a customer's switch
// (ADR 41 section 7).
func (l Log) Record(ctx context.Context, e Entry) error {
	for _, trail := range l.listTrails(e) {
		if err := l.write(ctx, e, trail); err != nil {
			return err
		}
	}
	return nil
}

func (l Log) listTrails(e Entry) []ids.UUID {
	switch {
	case e.TenantID.IsNil() || l.isPlatform(e.TenantID):
		return []ids.UUID{l.Platform}
	case e.Actor.isOperator() || e.OfPlatform:
		return []ids.UUID{e.TenantID, l.Platform}
	default:
		return []ids.UUID{e.TenantID}
	}
}

func (a Actor) isOperator() bool { return a.Caller == auth.CallerOperator }

// isPlatform tells the trail of Kumi from the one of a customer, never who calls.
func (l Log) isPlatform(tenantID ids.UUID) bool { return tenantID == l.Platform }

func (l Log) write(ctx context.Context, e Entry, trail ids.UUID) error {
	tx, err := pgtx.ReadTx(ctx)
	if err != nil {
		return err
	}
	headers, err := cloudevent.BuildHeaders(ctx, e.Actor.BuildEventActor())
	if err != nil {
		return fmt.Errorf("audit: build headers of %s: %w", e.Action, err)
	}
	fact := auditfact.Fact{
		ID: ids.NewV7(), Action: e.Action, TargetType: e.TargetType, TargetID: e.TargetID, Result: auditfact.ResultSuccess,
		ActorLabel: l.readLabel(e, trail), Reason: e.Reason, Version: e.Version, Details: e.Details,
		Operator: l.buildOperator(e), ClientIP: l.readClientIP(ctx, e, trail), OccurredAt: e.At,
	}
	msg, err := auditfact.BuildMessage(Product, trail, fact, headers)
	if err != nil {
		return fmt.Errorf("audit: build %s: %w", e.Action, err)
	}
	if err = outbox.Write(tenancy.WithTenant(ctx, tenancy.Tenant{ID: trail}), tx, msg); err != nil {
		return fmt.Errorf("audit: record %s: %w", e.Action, err)
	}
	return nil
}

// isForeign tells an act of a customer in the trail of Kumi, where the id is enough: neither the name nor the address of
// the person goes there.
func (l Log) isForeign(e Entry, trail ids.UUID) bool {
	return l.isPlatform(trail) && !e.Actor.isOperator()
}

// readLabel keeps the name of each side at home: the customer sees that Kumi acted, and by which id, not who the operator
// is (ADR 27).
func (l Log) readLabel(e Entry, trail ids.UUID) string {
	if l.isForeign(e, trail) || (e.Actor.isOperator() && !l.isPlatform(trail)) {
		return ""
	}
	return e.Actor.ReadLabel()
}

func (l Log) readClientIP(ctx context.Context, e Entry, trail ids.UUID) string {
	if l.isForeign(e, trail) {
		return ""
	}
	return auth.ReadClientIP(ctx)
}

// buildOperator fills the operator block when an operator acts on a customer tenant: id, role, reason and MFA, equal in
// both trails; the name goes only in the actor label of the platform's.
func (l Log) buildOperator(e Entry) *auditfact.Operator {
	if !e.Actor.isOperator() || e.TenantID.IsNil() || l.isPlatform(e.TenantID) {
		return nil
	}
	return &auditfact.Operator{ID: e.Actor.ReadID(), Role: auditfact.RoleKumiOperator, Reason: e.Reason, MFA: e.Actor.MFA,
		ApprovedBy: e.ApprovedBy}
}
