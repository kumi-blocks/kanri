package domain

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
)

type UnitOfWork interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type TenantRepository interface {
	// InsertPlatformTenant reports false when the platform tenant is already there.
	InsertPlatformTenant(ctx context.Context, t Tenant) (bool, error)
	InsertTenant(ctx context.Context, t Tenant) error
	LockTenant(ctx context.Context, id ids.UUID) (Tenant, error)
	UpdateTenant(ctx context.Context, t Tenant) error
	SaveCloseRequest(ctx context.Context, r CloseRequest) error
	LockCloseRequest(ctx context.Context, tenantID ids.UUID) (CloseRequest, bool, error)
	DeleteCloseRequest(ctx context.Context, tenantID ids.UUID) error
}

// Actor is who caused an event, for the actorid and actortype CloudEvents attributes.
type Actor struct {
	ID   string
	Type string
}

// RegistryOutbox writes the event of a tenant change in the transaction of the change.
type RegistryOutbox interface {
	AppendTenantEvent(ctx context.Context, t Tenant, eventType string, actor Actor) error
}

type PlanCatalog interface {
	GetPlanVersion(ctx context.Context, id string, version int) (commercial.PlanVersion, error)
}

type TenantReader interface {
	GetTenant(ctx context.Context, id ids.UUID) (Tenant, error)
	// ListTenants pages the customers: the platform tenant is not one of them.
	ListTenants(ctx context.Context, after ids.UUID, limit int) ([]Tenant, error)
	ListLiveTenantIDs(ctx context.Context) ([]ids.UUID, error)
}

// IdentityProvider is Kagi's PUT /v1/tenants/{tenant_id}.
type IdentityProvider interface {
	ApplyTenant(ctx context.Context, state IdentityState) error
}

type IdentityQueue interface {
	// ClaimPendingIdentities leases up to limit tenants whose Kagi state is behind, so another replica skips them.
	ClaimPendingIdentities(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]Tenant, error)
	ReadIdentityLag(ctx context.Context, now time.Time) (pending int, oldest time.Duration, err error)
}

// OverdueErasure is a closed tenant whose retention ended and whose data nobody confirmed as erased.
type OverdueErasure struct {
	TenantID   ids.UUID
	PurgeAfter time.Time
}

type ErasureReader interface {
	// ListOverdueErasures starts with the tenant that waits the longest.
	ListOverdueErasures(ctx context.Context, now time.Time) ([]OverdueErasure, error)
}

type PublishedVersion struct {
	TenantID ids.UUID
	Version  int64
	Removed  bool
}

// RecordedVersion is the version a tenant has in the database, published or not. Queued says the relay is still going
// to publish it, so it is late and not lost.
type RecordedVersion struct {
	TenantID ids.UUID
	Version  int64
	Removed  bool
	Queued   bool
}

// RegistryPublication is the database side of kanri.tenant.v1: one writer at a time, through a lock.
type RegistryPublication interface {
	// RunLocked runs fn holding the publication lock; ok is false when another replica holds it.
	RunLocked(ctx context.Context, fn func(ctx context.Context) error) (ok bool, err error)
	// HasUnpublishedTenants reports a tenant whose record in the topic is behind the database.
	HasUnpublishedTenants(ctx context.Context) (bool, error)
	ListRecordedVersions(ctx context.Context) ([]RecordedVersion, error)
	ListPublishedVersions(ctx context.Context) ([]PublishedVersion, error)
}

// RegistryTopic is the Kafka side of kanri.tenant.v1.
type RegistryTopic interface {
	PublishCheckpoint(ctx context.Context, c registry.Checkpoint) error
	PublishTombstone(ctx context.Context, id ids.UUID) error
	// ReadVersions reads the topic from its start: the last version of every tenant still in it.
	ReadVersions(ctx context.Context) (map[ids.UUID]int64, error)
}
