package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"

	"github.com/kumi-blocks/kanri/internal/licensing/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
)

// Deps is what every license change needs: the tenant locked while its contract is read, the license and the audit
// facts, all in one transaction.
type Deps struct {
	UnitOfWork  domain.UnitOfWork
	Licenses    domain.LicenseRepository
	Tenants     domain.TenantLocker
	Idempotency *idempotency.Store
	Audit       audit.Log
	Clock       clock.Clock
}

// recordAct puts the fact in the trail of the tenant and in the platform's, whoever acted (ADR 39 section 6).
func (d Deps) recordAct(ctx context.Context, l domain.License, actor audit.Actor, action, reason string) error {
	return d.Audit.Record(ctx, audit.Entry{Actor: actor, TenantID: l.TenantID, OfPlatform: true, Action: action, TargetType: "license",
		TargetID: l.ID.String(), Reason: reason, At: d.Clock.Now(), Details: map[string]any{"tenant_id": l.TenantID.String(), "kid": l.KeyID,
			"products": l.Claims.Products, "not_before": l.Claims.NotBefore, "expires_at": l.Claims.ExpiresAt,
			"registry_sha256": l.Claims.RegistrySHA256}})
}
