package command

import (
	"context"
	"strings"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

// SwitchExtensionInput has no tenant: the switch is always of the tenant of the actor, so nobody reaches another's.
type SwitchExtensionInput struct {
	Request   idempotency.Request
	Actor     audit.Actor
	Extension string
	Enabled   bool
	Reason    string
}

type SwitchExtension struct {
	deps LifecycleDeps
}

func NewSwitchExtension(deps LifecycleDeps) *SwitchExtension {
	return &SwitchExtension{deps: deps}
}

// Execute turns an extension of the caller's own tenant on or off. The fact goes to that tenant's trail with the
// reason, and Kiroku takes it even with the trail off (ADR 41 section 6).
func (uc *SwitchExtension) Execute(ctx context.Context, in SwitchExtensionInput) (domain.ExtensionState, error) {
	if err := domain.ValidateSwitchReason(in.Reason); err != nil {
		return domain.ExtensionState{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.ExtensionState, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.Actor.TenantID)
		if err != nil {
			return domain.ExtensionState{}, err
		}
		now := uc.deps.Clock.Now()
		changed, err := t.SwitchExtension(in.Extension, in.Enabled, now)
		state := t.DescribeExtension(in.Extension, now)
		if err != nil || !changed {
			return state, err
		}
		action := "extension.disabled"
		if in.Enabled {
			action = "extension.enabled"
		}
		return state, uc.deps.saveChange(ctx, t, in.Actor, change{event: domain.EventEntitlementsUpdated, action: action,
			reason: strings.TrimSpace(in.Reason), target: &target{kind: "extension", id: in.Extension},
			details: map[string]any{"effective_at": t.FindSwitchTime(in.Extension)}})
	})
}
