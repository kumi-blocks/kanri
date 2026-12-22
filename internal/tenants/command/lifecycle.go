package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

// LifecycleDeps is what every tenant change needs: the tenant, its event in the outbox and the audit fact in the
// trails it belongs to, all in the transaction of the Idempotency-Key.
type LifecycleDeps struct {
	Tenants     domain.TenantRepository
	Outbox      domain.RegistryOutbox
	Idempotency *idempotency.Store
	Audit       audit.Log
	Clock       clock.Clock
}

type target struct {
	kind string
	id   string
}

// change is what recordChange writes. A nil target is the tenant itself.
type change struct {
	event      string
	action     string
	reason     string
	approvedBy string
	target     *target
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
	if c.target == nil {
		c.target = &target{kind: "tenant", id: t.ID.String()}
	}
	return d.Audit.Record(ctx, audit.Entry{Actor: actor, TenantID: t.ID, Action: c.action, TargetType: c.target.kind, TargetID: c.target.id,
		Reason: c.reason, ApprovedBy: c.approvedBy, Version: t.Version, Details: c.details, At: d.Clock.Now()})
}

// describeContract is what the audit facts of a contract say about it.
func describeContract(t domain.Tenant) map[string]any {
	details := map[string]any{"kind": string(t.Kind), "plan_id": t.Plan.ID, "plan_version": t.Plan.Version}
	if t.ContractEndsOn != nil {
		details["contract_ends_on"] = string(*t.ContractEndsOn)
	}
	return details
}
