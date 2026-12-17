package command

import (
	"context"
	"log/slog"
	"time"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	identityBatch      = 50
	identityLease      = 30 * time.Second
	identityMinBackoff = time.Second
	identityMaxBackoff = 5 * time.Minute
)

type ReconcileIdentityDeps struct {
	LifecycleDeps
	UnitOfWork domain.UnitOfWork
	Queue      domain.IdentityQueue
	Identity   domain.IdentityProvider
	Logger     *slog.Logger
}

type ReconcileIdentityOutput struct {
	Applied   int
	Failed    int
	Activated int
}

// ReconcileIdentity calls Kagi until the organization of each tenant matches the desired version (ADR 09 section 3).
// Kagi is called outside any transaction; the result is written back only if the desired version did not move.
type ReconcileIdentity struct {
	deps ReconcileIdentityDeps
}

func NewReconcileIdentity(deps ReconcileIdentityDeps) *ReconcileIdentity {
	return &ReconcileIdentity{deps: deps}
}

func (uc *ReconcileIdentity) Execute(ctx context.Context) (ReconcileIdentityOutput, error) {
	var out ReconcileIdentityOutput
	claimed, err := uc.deps.Queue.ClaimPendingIdentities(ctx, uc.deps.Clock.Now(), identityLease, identityBatch)
	if err != nil {
		return out, err
	}
	for _, t := range claimed {
		state := t.BuildIdentityState()
		callErr := uc.deps.Identity.ApplyTenant(ctx, state)
		activated, err := uc.recordResult(ctx, state, callErr)
		if err != nil {
			return out, err
		}
		switch {
		case callErr != nil:
			out.Failed++
			uc.deps.Logger.WarnContext(ctx, "kagi did not apply the tenant", "tenant_id", t.ID.String(), "version", state.Version, "error", callErr)
		case activated:
			out.Applied++
			out.Activated++
		default:
			out.Applied++
		}
	}
	return out, nil
}

func (uc *ReconcileIdentity) recordResult(ctx context.Context, state domain.IdentityState, callErr error) (bool, error) {
	var activated bool
	err := uc.deps.UnitOfWork.RunInTx(ctx, func(ctx context.Context) error {
		t, err := uc.deps.Tenants.LockTenant(ctx, state.TenantID)
		if err != nil {
			return err
		}
		now := uc.deps.Clock.Now()
		if callErr != nil {
			t.MarkIdentityFailed(callErr.Error(), now.Add(computeBackoff(t.Identity.Attempts)))
			return uc.deps.Tenants.UpdateTenant(ctx, t)
		}
		if t.Identity.DesiredVersion != state.Version {
			t.Identity.AppliedVersion = max(t.Identity.AppliedVersion, state.Version)
			t.Identity.NextAttemptAt = now
			return uc.deps.Tenants.UpdateTenant(ctx, t)
		}
		if activated = t.MarkIdentityApplied(state.Version, now); activated {
			return uc.deps.saveChange(ctx, t, audit.System, change{event: domain.EventActivated, action: "tenant.activated"})
		}
		return uc.deps.Tenants.UpdateTenant(ctx, t)
	})
	return activated, err
}

func computeBackoff(attempts int) time.Duration {
	backoff := identityMinBackoff
	for range attempts {
		if backoff >= identityMaxBackoff/2 {
			return identityMaxBackoff
		}
		backoff *= 2
	}
	return backoff
}
