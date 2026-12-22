package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/licensing/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
)

type CancelLicenseInput struct {
	Request   idempotency.Request
	Actor     audit.Actor
	TenantID  ids.UUID
	LicenseID ids.UUID
	Reason    string
}

type CancelLicense struct {
	deps Deps
}

func NewCancelLicense(deps Deps) *CancelLicense {
	return &CancelLicense{deps: deps}
}

func (uc *CancelLicense) Execute(ctx context.Context, in CancelLicenseInput) (domain.View, error) {
	if err := domain.ValidateReason(in.Reason); err != nil {
		return domain.View{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.View, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return domain.View{}, err
		}
		l, err := uc.deps.Licenses.LockLicense(ctx, t.ID, in.LicenseID)
		if err != nil {
			return domain.View{}, err
		}
		now := uc.deps.Clock.Now()
		if err = l.Cancel(in.Actor.ReadID(), in.Reason, now); err != nil {
			return domain.View{}, err
		}
		if err = uc.deps.Licenses.SaveCancellation(ctx, l); err != nil {
			return domain.View{}, err
		}
		return l.Describe(t, now), uc.deps.recordAct(ctx, l, in.Actor, "license.cancelled", *l.CancelReason)
	})
}
