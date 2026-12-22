package domain

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
)

var (
	start   = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	starter = commercial.PlanVersion{PlanID: "starter", Version: 1, Products: map[string]commercial.ProductTerms{
		"kura": {Rate: &tenancy.Rate{RPS: 50, Burst: 100}, ResourceLimits: map[string]int64{"ledgers": 5}},
	}}
)

func newTenant() Tenant {
	return NewTenant(ids.NewV7(), " Acme ", tenancy.KindSaaS, Contract{Plan: starter}, start)
}

func assertCode(t *testing.T, err error, def errs.Definition) {
	t.Helper()
	if !errs.HasCode(err, def) {
		t.Fatalf("error = %v, want %s", err, def.Code)
	}
}

func TestNewTenantStartsProvisioningWithTheTrailOnAndNagareOff(t *testing.T) {
	tenant := newTenant()
	if tenant.Status != tenancy.StatusProvisioning || tenant.Version != 1 || tenant.Name != "Acme" {
		t.Fatalf("tenant = %+v", tenant)
	}
	if got := commercial.ListProductNames(tenant.Products); len(got) != 1 || got[0] != "kura" {
		t.Fatalf("products = %v", got)
	}
	record := tenant.BuildRecord()
	if !record.IsExtensionOn("kiroku", start) || record.IsExtensionOn("nagare", start) || len(record.Extensions) != 2 {
		t.Fatalf("extensions = %+v", record.Extensions)
	}
	if got := tenant.BuildIdentityState().Products; !slices.Equal(got, []string{"kiroku", "kura", "nagare"}) {
		t.Fatalf("products in kagi = %v, want the products and every extension, on or off", got)
	}
	if tenant.Identity.DesiredVersion != 1 || tenant.Identity.PendingSince == nil {
		t.Fatalf("identity = %+v", tenant.Identity)
	}
}

func TestTransitionsFollowTheStateMachine(t *testing.T) {
	tenant := newTenant()
	assertCode(t, tenant.Suspend(ReasonPayment, start), ErrInvalidTransition)
	assertCode(t, tenant.Reactivate(start), ErrInvalidTransition)
	assertCode(t, tenant.CheckClosable(), ErrInvalidTransition)

	if !tenant.MarkIdentityApplied(1, start) || tenant.Status != tenancy.StatusActive || tenant.Version != 2 {
		t.Fatalf("after the first apply: %+v", tenant)
	}
	assertCode(t, tenant.Activate(start), ErrInvalidTransition)
	assertCode(t, tenant.Suspend("boredom", start), errs.InvalidField)
	if err := tenant.Suspend(ReasonFraud, start); err != nil || tenant.Status != tenancy.StatusSuspended || *tenant.StatusReason != ReasonFraud {
		t.Fatalf("suspend: %v %+v", err, tenant)
	}
	assertCode(t, tenant.Suspend(ReasonFraud, start), ErrInvalidTransition)
	if err := tenant.Reactivate(start); err != nil || tenant.Status != tenancy.StatusActive || tenant.StatusReason != nil {
		t.Fatalf("reactivate: %v %+v", err, tenant)
	}
	if err := tenant.Close("contract ended", start); err != nil || tenant.Status != tenancy.StatusClosed {
		t.Fatalf("close: %v %+v", err, tenant)
	}
	if !tenant.PurgeAfter.Equal(start.Add(90 * 24 * time.Hour)) {
		t.Fatalf("purge_after = %v", tenant.PurgeAfter)
	}
	assertCode(t, tenant.Reactivate(start), ErrInvalidTransition)
	_, err := tenant.ChangeContract(Contract{Plan: starter}, start)
	assertCode(t, err, ErrInvalidTransition)
	if tenant.Version != 5 || tenant.Identity.DesiredVersion != 5 {
		t.Fatalf("every change bumps the record and Kagi: version %d desired %d", tenant.Version, tenant.Identity.DesiredVersion)
	}
}

func TestChangeContractBumpsOnlyWhatChanged(t *testing.T) {
	tenant := newTenant()
	changed, err := tenant.ChangeContract(Contract{Plan: starter}, start)
	if err != nil || changed || tenant.Version != 1 {
		t.Fatalf("same contract: changed %v version %d %v", changed, tenant.Version, err)
	}
	faster := commercial.Overrides{"kura": {Rate: &tenancy.Rate{RPS: 500, Burst: 1000}}}
	changed, err = tenant.ChangeContract(Contract{Plan: starter, Overrides: faster}, start)
	if err != nil || !changed || tenant.Version != 2 || tenant.Identity.DesiredVersion != 1 {
		t.Fatalf("new rate: changed %v version %d desired %d %v", changed, tenant.Version, tenant.Identity.DesiredVersion, err)
	}
	if tenant.Products["kura"].Rate.RPS != 500 || tenant.Products["kura"].ResourceLimits["ledgers"] != 5 {
		t.Fatalf("kura = %+v", tenant.Products["kura"])
	}
	more := commercial.PlanVersion{PlanID: "starter", Version: 2, Products: map[string]commercial.ProductTerms{"kura": {}, "mado": {}}}
	if changed, _ = tenant.ChangeContract(Contract{Plan: more}, start); !changed || tenant.Identity.DesiredVersion != 2 {
		t.Fatalf("new product must reach Kagi: desired %d", tenant.Identity.DesiredVersion)
	}
}

func TestIdentityFailureKeepsTheTenantAndRecordsTheError(t *testing.T) {
	tenant := newTenant()
	tenant.MarkIdentityFailed("kagi is down", start.Add(time.Second))
	if tenant.Status != tenancy.StatusProvisioning || tenant.Identity.Attempts != 1 || tenant.Identity.LastError == "" {
		t.Fatalf("identity = %+v", tenant.Identity)
	}
	tenant.MarkIdentityApplied(1, start)
	if tenant.Identity.Attempts != 0 || tenant.Identity.LastError != "" {
		t.Fatalf("identity after success = %+v", tenant.Identity)
	}
}

func TestCloseRequestNeedsAnotherOperatorWithinOneDay(t *testing.T) {
	req, err := NewCloseRequest(ids.NewV7(), "op-ana", " end ", start)
	if err != nil || req.Reason != "end" {
		t.Fatalf("request = %+v %v", req, err)
	}
	assertCode(t, req.CheckApprover("op-ana", start), ErrCloseNotApproved)
	assertCode(t, req.CheckApprover("", start), ErrCloseNotApproved)
	assertCode(t, req.CheckApprover("op-bruno", start.Add(25*time.Hour)), ErrCloseNotApproved)
	if err = req.CheckApprover("op-bruno", start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, err = NewCloseRequest(ids.NewV7(), "op-ana", "  ", start)
	assertCode(t, err, errs.InvalidField)
}

func newBYOCTenant(t *testing.T) Tenant {
	t.Helper()
	contract := Contract{Plan: starter, EndsOn: new(Date("2027-12-31"))}
	if err := contract.Validate(tenancy.KindBYOC); err != nil {
		t.Fatal(err)
	}
	return NewTenant(ids.NewV7(), "Acme", tenancy.KindBYOC, contract, start)
}

func TestABYOCTenantHasOneRecordForUsAndAnotherForItsFile(t *testing.T) {
	tenant := newBYOCTenant(t)

	ours := tenant.BuildRecord()
	if ours.Kind != tenancy.KindBYOC || len(ours.Products) != 0 || len(ours.Extensions) != 1 || !ours.Extensions["kiroku"].AlwaysOn {
		t.Fatalf("record in our registry = %+v, want only the trail of its account", ours)
	}
	file := tenant.BuildFileRecord()
	if file.Kind != "" || len(file.Products) != 1 || !file.Extensions["kiroku"].AlwaysOn || !file.Extensions["nagare"].AlwaysOn {
		t.Fatalf("record of its file = %+v, want no kind, the products and both extensions", file)
	}
	if err := errors.Join(ours.Validate(), file.Validate()); err != nil {
		t.Fatal(err)
	}
	if got := tenant.BuildIdentityState().Products; !slices.Equal(got, []string{"kiroku"}) {
		t.Fatalf("products in kagi = %v", got)
	}
}

func TestABYOCContractNeedsAnEnd(t *testing.T) {
	assertCode(t, Contract{Plan: starter}.Validate(tenancy.KindBYOC), errs.InvalidField)
	tenant := newBYOCTenant(t)
	_, err := tenant.ChangeContract(Contract{Plan: starter}, start)
	assertCode(t, err, errs.InvalidField)
	if changed, err := tenant.ChangeContract(Contract{Plan: starter, EndsOn: new(Date("2028-12-31"))}, start); err != nil || changed || *tenant.ContractEndsOn != "2028-12-31" {
		t.Fatalf("new end: changed %v %v %+v", changed, err, tenant)
	}
}

func TestThePlatformTenantHasNoContractNorLifecycle(t *testing.T) {
	tenant := NewPlatformTenant(ids.NewV7(), start)
	if tenant.Status != tenancy.StatusActive || tenant.Plan != nil || tenant.Identity.DesiredVersion != tenant.Identity.AppliedVersion {
		t.Fatalf("tenant = %+v", tenant)
	}
	record := tenant.BuildRecord()
	if err := record.Validate(); err != nil || record.Kind != tenancy.KindPlatform || len(record.Products) != 0 || !record.Extensions["kiroku"].AlwaysOn {
		t.Fatalf("record = %+v %v", record, err)
	}
	assertCode(t, tenant.Suspend(ReasonFraud, start), ErrTenantKindNotSupported)
	assertCode(t, tenant.Reactivate(start), ErrTenantKindNotSupported)
	assertCode(t, tenant.Close("end", start), ErrTenantKindNotSupported)
	_, err := tenant.ChangeContract(Contract{Plan: starter}, start)
	assertCode(t, err, ErrTenantKindNotSupported)
	if tenant.Version != 1 {
		t.Fatalf("version = %d", tenant.Version)
	}
}

func TestOnlySaaSAndBYOCAreCreated(t *testing.T) {
	for _, kind := range []tenancy.Kind{tenancy.KindPlatform, "", "other"} {
		assertCode(t, ValidateKind(kind), errs.InvalidField)
	}
}

func TestDatesOfAContract(t *testing.T) {
	for _, raw := range []string{"", "2027-02-30", "31/12/2027", "2027-12-31T00:00:00Z"} {
		_, err := ParseDate(raw)
		assertCode(t, err, errs.InvalidField)
	}
	date, err := ParseDate("2027-12-31")
	if err != nil {
		t.Fatal(err)
	}
	end, err := date.ComputeEndOfDay(30)
	if err != nil || end.Format(time.RFC3339) != "2028-01-30T23:59:59Z" {
		t.Fatalf("end = %v %v", end, err)
	}
}
