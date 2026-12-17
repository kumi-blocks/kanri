package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type ApproveCloseInput struct {
	Request  idempotency.Request
	Actor    audit.Actor
	TenantID ids.UUID
}

type ApproveClose struct {
	deps LifecycleDeps
}

func NewApproveClose(deps LifecycleDeps) *ApproveClose {
	return &ApproveClose{deps: deps}
}

// Execute is the second operator: another subject, with MFA, within the request's 24 h. The tenant closes for good.
func (uc *ApproveClose) Execute(ctx context.Context, in ApproveCloseInput) (domain.Tenant, error) {
	if err := requireMFA(in.Actor); err != nil {
		return domain.Tenant{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.Tenant, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return t, err
		}
		req, found, err := uc.deps.Tenants.LockCloseRequest(ctx, t.ID)
		if err != nil {
			return t, err
		}
		if !found {
			return t, errs.New(domain.ErrCloseNotApproved, "the tenant has no close request")
		}
		now := uc.deps.Clock.Now()
		if err = req.CheckApprover(in.Actor.ReadID(), now); err != nil {
			return t, err
		}
		if err = t.Close(req.Reason, now); err != nil {
			return t, err
		}
		if err = uc.deps.Tenants.DeleteCloseRequest(ctx, t.ID); err != nil {
			return t, err
		}
		return t, uc.deps.saveChange(ctx, t, in.Actor, change{event: domain.EventClosed, action: "tenant.closed", reason: req.Reason,
			approvedBy: in.Actor.ReadID(), details: map[string]any{"requested_by": req.RequestedBy, "purge_after": t.PurgeAfter}})
	})
}
