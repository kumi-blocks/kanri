package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type RequestCloseInput struct {
	Request  idempotency.Request
	Actor    audit.Actor
	TenantID ids.UUID
	Reason   string
}

type RequestClose struct {
	deps LifecycleDeps
}

func NewRequestClose(deps LifecycleDeps) *RequestClose {
	return &RequestClose{deps: deps}
}

// Execute is the first of the two operators: it opens a request that a second operator approves within 24 h.
func (uc *RequestClose) Execute(ctx context.Context, in RequestCloseInput) (domain.CloseRequest, error) {
	if err := requireMFA(in.Actor); err != nil {
		return domain.CloseRequest{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.CloseRequest, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return domain.CloseRequest{}, err
		}
		if err = t.CheckClosable(); err != nil {
			return domain.CloseRequest{}, err
		}
		now := uc.deps.Clock.Now()
		if open, found, lockErr := uc.deps.Tenants.LockCloseRequest(ctx, t.ID); lockErr != nil {
			return domain.CloseRequest{}, lockErr
		} else if found && open.IsOpen(now) {
			return domain.CloseRequest{}, errs.Newf(errs.Conflict, "tenant %s already has a close request until %s", t.ID, open.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"))
		}
		req, err := domain.NewCloseRequest(t.ID, in.Actor.ReadID(), in.Reason, now)
		if err != nil {
			return req, err
		}
		if err = uc.deps.Tenants.SaveCloseRequest(ctx, req); err != nil {
			return req, err
		}
		return req, uc.deps.recordChange(ctx, t, in.Actor, change{action: "tenant.close_requested", reason: req.Reason})
	})
}
