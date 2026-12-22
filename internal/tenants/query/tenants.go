package query

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

type Page struct {
	Tenants []domain.Tenant
	Next    *ids.UUID
}

type Tenants struct {
	reader domain.TenantReader
}

func NewTenants(reader domain.TenantReader) *Tenants {
	return &Tenants{reader: reader}
}

func (q *Tenants) GetTenant(ctx context.Context, id ids.UUID) (domain.Tenant, error) {
	return q.reader.GetTenant(ctx, id)
}

// ListTenants pages by id; Next is the cursor of the following page, nil on the last one.
func (q *Tenants) ListTenants(ctx context.Context, after ids.UUID, limit int) (Page, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)
	list, err := q.reader.ListTenants(ctx, after, limit+1)
	if err != nil {
		return Page{}, err
	}
	page := Page{Tenants: list}
	if len(list) > limit {
		page.Tenants = list[:limit]
		next := list[limit-1].ID
		page.Next = &next
	}
	return page, nil
}
