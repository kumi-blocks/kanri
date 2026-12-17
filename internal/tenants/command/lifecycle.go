package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

// LifecycleDeps is what every tenant change needs: the tenant, its event in the outbox and the audit fact in the
// tenant's trail, all in the transaction of the Idempotency-Key.
type LifecycleDeps struct {
	Tenants     domain.TenantRepository
	Outbox      domain.RegistryOutbox
	Idempotency *idempotency.Store
	Audit       audit.Log
	Clock       clock.Clock
}

type change struct {
	event      string
	action     string
	reason     string
	approvedBy string
	details    map[string]any
}

func (d LifecycleDeps) saveChange(ctx context.Context, t domain.Tenant, actor audit.Actor, c change) error {
	if err := d.Tenants.UpdateTenant(ctx, t); err != nil {
		return err
	}
	return d.recordChange(ctx, t, actor, c)
}

func (d LifecycleDeps) recordChange(ctx context.Context, t domain.Tenant, actor audit.Actor, c change) error {
	if c.event != "" {
		if err := d.Outbox.AppendTenantEvent(ctx, t, c.event, domain.Actor{ID: actor.ReadID(), Type: actor.ReadType()}); err != nil {
			return err
		}
	}
	return d.Audit.Record(ctx, audit.Entry{Actor: actor, TenantID: t.ID, Action: c.action, TargetType: "tenant", TargetID: t.ID.String(),
		Reason: c.reason, ApprovedBy: c.approvedBy, Version: t.Version, Details: c.details, At: d.Clock.Now()})
}

// requireMFA keeps suspending and closing to people who proved a second factor (ADR 09, U5).
func requireMFA(actor audit.Actor) error {
	if !actor.MFA {
		return errs.New(domain.ErrMFARequired, "this action needs a token with amr mfa")
	}
	return nil
}
