package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type RepublishRegistryInput struct {
	Request idempotency.Request
	Actor   audit.Actor
}

type RepublishRegistryOutput struct {
	Tenants int `json:"tenants"`
}

type RepublishRegistryDeps struct {
	LifecycleDeps
	Reader domain.TenantReader
}

type RepublishRegistry struct {
	deps RepublishRegistryDeps
}

func NewRepublishRegistry(deps RepublishRegistryDeps) *RepublishRegistry {
	return &RepublishRegistry{deps: deps}
}

// Execute writes every live tenant again at its current version; the products ignore what they already have.
func (uc *RepublishRegistry) Execute(ctx context.Context, in RepublishRegistryInput) (RepublishRegistryOutput, error) {
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (RepublishRegistryOutput, error) {
		list, err := uc.deps.Reader.ListLiveTenantIDs(ctx)
		if err != nil {
			return RepublishRegistryOutput{}, err
		}
		if err = republishTenants(ctx, uc.deps.LifecycleDeps, list, in.Actor); err != nil {
			return RepublishRegistryOutput{}, err
		}
		return RepublishRegistryOutput{Tenants: len(list)}, nil
	})
}

func republishTenants(ctx context.Context, deps LifecycleDeps, list []ids.UUID, actor audit.Actor) error {
	for _, id := range list {
		t, err := deps.Tenants.LockTenant(ctx, id)
		if err != nil {
			return err
		}
		if err = deps.recordChange(ctx, t, actor, change{event: domain.EventRepublished, action: "tenant.republished"}); err != nil {
			return err
		}
	}
	return nil
}
