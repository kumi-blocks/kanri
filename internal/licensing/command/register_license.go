package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-license/go/license"

	"github.com/kumi-blocks/kanri/internal/licensing/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
)

type RegisterLicenseInput struct {
	Request  idempotency.Request
	Actor    audit.Actor
	TenantID ids.UUID
	Token    string
	Reason   string
}

type RegisterLicense struct {
	deps     Deps
	verifier *license.Verifier
}

func NewRegisterLicense(deps Deps, verifier *license.Verifier) *RegisterLicense {
	return &RegisterLicense{deps: deps, verifier: verifier}
}

// Execute keeps a license signed offline from a draft. The one the tenant had becomes superseded in the same
// transaction, so there is never more than one current.
func (uc *RegisterLicense) Execute(ctx context.Context, in RegisterLicenseInput) (domain.View, error) {
	if err := domain.ValidateReason(in.Reason); err != nil {
		return domain.View{}, err
	}
	token, err := domain.ReadToken(uc.verifier, in.Token)
	if err != nil {
		return domain.View{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.View, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return domain.View{}, err
		}
		now := uc.deps.Clock.Now()
		l, err := token.BuildLicense(t, in.Actor.ReadID(), in.Reason, now)
		if err != nil {
			return domain.View{}, err
		}
		if err = uc.deps.Licenses.SupersedeCurrent(ctx, t.ID, l.ID); err != nil {
			return domain.View{}, err
		}
		if err = uc.deps.Licenses.InsertLicense(ctx, l); err != nil {
			return domain.View{}, err
		}
		return l.Describe(t, now), uc.deps.recordAct(ctx, l, in.Actor, "license.registered", l.Reason)
	})
}
