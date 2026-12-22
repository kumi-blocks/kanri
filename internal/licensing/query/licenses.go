package query

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/licensing/domain"
	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type Licenses struct {
	licenses domain.LicenseReader
	tenants  domain.TenantReader
	ids      *ids.Generator
	clock    clock.Clock
}

func NewLicenses(licenses domain.LicenseReader, reader domain.TenantReader, c clock.Clock) *Licenses {
	return &Licenses{licenses: licenses, tenants: reader, ids: ids.NewGenerator(c), clock: c}
}

// BuildDraft writes nothing: a draft exists only in the hands of the operator, until its token is registered.
func (q *Licenses) BuildDraft(ctx context.Context, tenantID ids.UUID) ([]byte, error) {
	t, err := q.tenants.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	id, err := q.ids.NewV7()
	if err != nil {
		return nil, err
	}
	draft, err := domain.BuildDraft(t, id, q.clock.Now())
	if err != nil {
		return nil, err
	}
	return draft.BuildArchive()
}

func (q *Licenses) ListTenantLicenses(ctx context.Context, tenantID ids.UUID) ([]domain.View, error) {
	t, err := q.tenants.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	list, err := q.licenses.ListTenantLicenses(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	now := q.clock.Now()
	out := make([]domain.View, 0, len(list))
	for _, l := range list {
		out = append(out, l.Describe(t, now))
	}
	return out, nil
}

// ListExpiring is the current licenses of every tenant that expire within days, the expired ones included.
func (q *Licenses) ListExpiring(ctx context.Context, days int) ([]domain.View, error) {
	now := q.clock.Now()
	list, err := q.licenses.ListCurrentUntil(ctx, now.Add(time.Duration(days)*24*time.Hour))
	if err != nil {
		return nil, err
	}
	owners := make([]ids.UUID, 0, len(list))
	for _, l := range list {
		owners = append(owners, l.TenantID)
	}
	found, err := q.tenants.ListTenantsByID(ctx, owners)
	if err != nil {
		return nil, err
	}
	byID := make(map[ids.UUID]tenants.Tenant, len(found))
	for _, t := range found {
		byID[t.ID] = t
	}
	out := make([]domain.View, 0, len(list))
	for _, l := range list {
		out = append(out, l.Describe(byID[l.TenantID], now))
	}
	return out, nil
}
