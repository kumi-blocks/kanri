package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	// GraceDays is how long a license outlives its contract, and MaxTermMonths the most it lives (ADR 39 section 4).
	GraceDays     = 30
	MaxTermMonths = 13
	WarnDays      = 60
)

// Draft is what the operator signs offline. Everything in it comes from the contract, so nobody can license what was
// not contracted. TenantsFile is nil in the license of our own SaaS.
type Draft struct {
	Claims      license.License
	TenantsFile []byte
}

// BuildDraft needs t as read from the database: the updated_at in memory has more precision than the stored one, and
// the file would have another hash.
func BuildDraft(t tenants.Tenant, id ids.UUID, now time.Time) (Draft, error) {
	return buildDraft(t, id, now.UTC().Truncate(time.Second), now)
}

func buildDraft(t tenants.Tenant, id ids.UUID, notBefore, now time.Time) (Draft, error) {
	if err := checkLicensable(t); err != nil {
		return Draft{}, err
	}
	products := listProducts(t)
	if len(products) == 0 {
		return Draft{}, errs.New(ErrContractMismatch, "the contract has no product to license")
	}
	expiresAt, err := computeExpiry(t.ContractEndsOn, notBefore)
	if err != nil {
		return Draft{}, err
	}
	if !expiresAt.After(now) {
		return Draft{}, errs.Newf(ErrContractMismatch, "the contract ended on %s and its %d days of grace passed", *t.ContractEndsOn, GraceDays)
	}
	draft := Draft{Claims: license.License{
		ID: id.String(), Customer: t.Name, DeploymentID: t.ID.String(), Products: products,
		NotBefore: notBefore, ExpiresAt: expiresAt, WarnDays: WarnDays,
	}}
	if t.Kind == tenancy.KindPlatform {
		return draft, nil
	}
	if draft.TenantsFile, err = registry.EncodeFile([]registry.Record{t.BuildFileRecord()}); err != nil {
		return Draft{}, fmt.Errorf("licensing: encode tenants file: %w", err)
	}
	draft.Claims.RegistrySHA256 = license.HashRegistry(draft.TenantsFile)
	return draft, nil
}

func checkLicensable(t tenants.Tenant) error {
	if t.Kind != tenancy.KindBYOC && t.Kind != tenancy.KindPlatform {
		return errs.Newf(tenants.ErrTenantKindNotSupported, "a %s tenant runs under the license of Kumi", t.Kind)
	}
	if t.Status != tenancy.StatusActive {
		return errs.Newf(tenants.ErrInvalidTransition, "cannot license a tenant that is %s", t.Status)
	}
	return nil
}

// listProducts is what a license covers: the products of the contract, or all that Kumi sells in its own SaaS.
func listProducts(t tenants.Tenant) []string {
	if t.Kind == tenancy.KindPlatform {
		return slices.Sorted(slices.Values(commercial.SoldProducts))
	}
	return commercial.ListProductNames(t.Products)
}

func computeExpiry(endsOn *tenants.Date, notBefore time.Time) (time.Time, error) {
	limit := notBefore.AddDate(0, MaxTermMonths, 0)
	if endsOn == nil {
		return limit, nil
	}
	end, err := endsOn.ComputeEndOfDay(GraceDays)
	if err != nil || limit.Before(end) {
		return limit, err
	}
	return end, nil
}

// BuildArchive is the zip the kumi-license CLI signs.
func (d Draft) BuildArchive() ([]byte, error) {
	claims, err := json.Marshal(d.Claims)
	if err != nil {
		return nil, fmt.Errorf("licensing: encode claims: %w", err)
	}
	return buildArchive(archiveFile{name: ClaimsFileName, content: claims}, archiveFile{name: TenantsFileName, content: d.TenantsFile})
}
