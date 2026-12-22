package domain

import (
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
)

func newActiveTenant(t *testing.T) Tenant {
	t.Helper()
	tenant := newTenant()
	if err := tenant.Activate(start); err != nil {
		t.Fatal(err)
	}
	return tenant
}

// newRecordingTenant is an active tenant whose customer turned the trail on, in effect at start.
func newRecordingTenant(t *testing.T) Tenant {
	t.Helper()
	tenant := newActiveTenant(t)
	mustSwitch(t, &tenant, "kiroku", true, start.Add(-SwitchDelay))
	return tenant
}

func mustSwitch(t *testing.T, tenant *Tenant, name string, enabled bool, now time.Time) {
	t.Helper()
	changed, err := tenant.SwitchExtension(name, enabled, now)
	if err != nil || !changed {
		t.Fatalf("switch %s to %v: changed %v %v", name, enabled, changed, err)
	}
	if err = tenant.BuildRecord().Validate(); err != nil {
		t.Fatal(err)
	}
}

func assertOn(t *testing.T, tenant Tenant, name string, at time.Time, want bool) {
	t.Helper()
	if got := tenant.BuildRecord().IsExtensionOn(name, at); got != want {
		t.Fatalf("%s at %v = %v, want %v: %+v", name, at, got, want, tenant.Extensions[name])
	}
}

func TestASwitchTakesEffectTwoMinutesLater(t *testing.T) {
	tenant := newRecordingTenant(t)
	version, desired := tenant.Version, tenant.Identity.DesiredVersion
	now := start.Add(time.Hour)
	mustSwitch(t, &tenant, "kiroku", false, now)

	state := tenant.DescribeExtension("kiroku", now)
	if !state.Enabled || state.Desired || state.EffectiveAt == nil || !state.EffectiveAt.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("state = %+v", state)
	}
	assertOn(t, tenant, "kiroku", now.Add(2*time.Minute-time.Nanosecond), true)
	assertOn(t, tenant, "kiroku", now.Add(2*time.Minute), false)
	after := tenant.DescribeExtension("kiroku", now.Add(3*time.Minute))
	if after.Enabled || after.Desired || after.EffectiveAt != nil {
		t.Fatalf("state after = %+v", after)
	}
	if tenant.Version != version+1 || tenant.Identity.DesiredVersion != desired {
		t.Fatalf("version %d, desired in kagi %d: a switch goes to the products and not to Kagi", tenant.Version, tenant.Identity.DesiredVersion)
	}

	mustSwitch(t, &tenant, "nagare", true, now)
	assertOn(t, tenant, "nagare", now.Add(time.Minute), false)
	assertOn(t, tenant, "nagare", now.Add(2*time.Minute), true)
}

func TestTheFirstTurningOnOpensTheFirstWindow(t *testing.T) {
	for _, name := range commercial.Extensions {
		tenant := newActiveTenant(t)
		if state := tenant.DescribeExtension(name, start); state.Enabled || state.Desired || state.AlwaysOn || state.EffectiveAt != nil {
			t.Fatalf("%s of a new tenant = %+v", name, state)
		}
		mustSwitch(t, &tenant, name, true, start)
		if windows := tenant.Extensions[name].Windows; len(windows) != 1 || !windows[0].From.Equal(start.Add(SwitchDelay)) || windows[0].To != nil {
			t.Fatalf("%s windows = %+v", name, windows)
		}
		assertOn(t, tenant, name, start.Add(SwitchDelay-time.Nanosecond), false)
		assertOn(t, tenant, name, start.Add(SwitchDelay), true)
	}
}

func TestTheSameDesiredStateChangesNothing(t *testing.T) {
	tenant := newRecordingTenant(t)
	check := func(name string, enabled bool, now time.Time) {
		t.Helper()
		before := tenant.Version
		if changed, err := tenant.SwitchExtension(name, enabled, now); err != nil || changed || tenant.Version != before {
			t.Fatalf("%s %v: changed %v version %d %v", name, enabled, changed, tenant.Version, err)
		}
	}
	check("kiroku", true, start)
	check("nagare", false, start)
	mustSwitch(t, &tenant, "kiroku", false, start)
	check("kiroku", false, start.Add(time.Minute))
	check("kiroku", false, start.Add(time.Hour))
}

func TestTurningOnAgainWithinTheTwoMinutesOpensAnotherWindow(t *testing.T) {
	tenant := newRecordingTenant(t)
	off := start.Add(time.Hour)
	mustSwitch(t, &tenant, "kiroku", false, off)
	mustSwitch(t, &tenant, "kiroku", true, off.Add(time.Minute))

	if windows := tenant.Extensions["kiroku"].Windows; len(windows) != 2 || !windows[0].To.Equal(off.Add(2*time.Minute)) || !windows[1].From.Equal(off.Add(3*time.Minute)) {
		t.Fatalf("windows = %+v, want the closing kept", windows)
	}
	assertOn(t, tenant, "kiroku", off.Add(150*time.Second), false)
	assertOn(t, tenant, "kiroku", off.Add(3*time.Minute), true)
	state := tenant.DescribeExtension("kiroku", off.Add(150*time.Second))
	if state.Enabled || !state.Desired || !state.EffectiveAt.Equal(off.Add(3*time.Minute)) {
		t.Fatalf("state in the gap = %+v", state)
	}

	mustSwitch(t, &tenant, "kiroku", false, off.Add(-time.Minute))
	if state = tenant.DescribeExtension("kiroku", off.Add(time.Hour)); state.Enabled {
		t.Fatalf("a replica with a late clock: %+v", state)
	}
}

func TestOldWindowsLeaveTheRecordButNeverTheLastOne(t *testing.T) {
	tenant := newRecordingTenant(t)
	mustSwitch(t, &tenant, "kiroku", false, start)
	mustSwitch(t, &tenant, "kiroku", true, start.Add(time.Hour))
	mustSwitch(t, &tenant, "kiroku", false, start.Add(2*time.Hour))
	if n := len(tenant.Extensions["kiroku"].Windows); n != 2 {
		t.Fatalf("windows = %d", n)
	}
	mustSwitch(t, &tenant, "kiroku", true, start.Add(31*24*time.Hour))
	if windows := tenant.Extensions["kiroku"].Windows; len(windows) != 2 || !windows[0].From.Equal(start.Add(time.Hour+SwitchDelay)) {
		t.Fatalf("windows = %+v, want the last closed one and the new one", windows)
	}
}

func TestTheRecordOfATenantDoesNotGrowWithoutEnd(t *testing.T) {
	tenant := newRecordingTenant(t)
	now := start
	for range MaxWindows - 1 {
		mustSwitch(t, &tenant, "kiroku", false, now)
		mustSwitch(t, &tenant, "kiroku", true, now.Add(time.Minute))
		now = now.Add(5 * time.Minute)
	}
	mustSwitch(t, &tenant, "kiroku", false, now)
	_, err := tenant.SwitchExtension("kiroku", true, now.Add(time.Hour))
	assertCode(t, err, errs.QuotaExceeded)
	mustSwitch(t, &tenant, "kiroku", true, now.Add(WindowRetention+time.Hour))
}

func TestWhoHasNoSwitch(t *testing.T) {
	byoc, platform, suspended := newBYOCTenant(t), NewPlatformTenant(ids.NewV7(), start), newActiveTenant(t)
	if err := errorsOf(byoc.Activate(start), suspended.Suspend(ReasonPayment, start)); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		_, err := byoc.SwitchExtension("kiroku", enabled, start)
		assertCode(t, err, ErrTenantKindNotSupported)
		_, err = platform.SwitchExtension("kiroku", enabled, start)
		assertCode(t, err, ErrTenantKindNotSupported)
		_, err = suspended.SwitchExtension("kiroku", enabled, start)
		assertCode(t, err, ErrInvalidTransition)
	}
	if state := byoc.DescribeExtension("nagare", start); !state.Enabled || !state.Desired || !state.AlwaysOn || state.EffectiveAt != nil {
		t.Fatalf("byoc nagare = %+v", state)
	}
	active := newActiveTenant(t)
	_, err := active.SwitchExtension("kura", false, start)
	assertCode(t, err, errs.InvalidField)
}

func errorsOf(list ...error) error {
	for _, err := range list {
		if err != nil {
			return err
		}
	}
	return nil
}

// TestNothingAnOperatorDoesMovesTheSwitchOfTheTrail runs every change an operator can make on a tenant with the trail
// never on, on, and turned off by the customer: the windows stay the same, whatever the plan says about Kiroku.
func TestNothingAnOperatorDoesMovesTheSwitchOfTheTrail(t *testing.T) {
	plans := map[string]commercial.PlanVersion{
		"no extensions": {PlanID: "bare", Version: 1, Products: map[string]commercial.ProductTerms{"kura": {}}},
		"no products":   {PlanID: "empty", Version: 1},
		"only nagare": {PlanID: "nagare", Version: 1, Products: map[string]commercial.ProductTerms{"kura": {}},
			Extensions: map[string]commercial.ExtensionTerms{"nagare": {ResourceLimits: map[string]int64{"webhooks": 5}}}},
		"kiroku at zero": {PlanID: "zero", Version: 1, Products: map[string]commercial.ProductTerms{"kura": {}},
			Extensions: map[string]commercial.ExtensionTerms{"kiroku": {ResourceLimits: map[string]int64{"exports": 0}}}},
	}
	off := start.Add(time.Hour)
	never, on, turnedOff := newActiveTenant(t), newRecordingTenant(t), newRecordingTenant(t)
	mustSwitch(t, &turnedOff, "kiroku", false, start)
	for name, plan := range plans {
		for _, tenant := range []Tenant{never, on, turnedOff} {
			tenant.Extensions = maps.Clone(tenant.Extensions)
			windows := tenant.Extensions["kiroku"].Windows
			check := func(step string, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%s: %s: %v", name, step, err)
				}
				if got := tenant.Extensions["kiroku"].Windows; !reflect.DeepEqual(got, windows) {
					t.Fatalf("%s: %s: windows = %+v, want %+v", name, step, got, windows)
				}
			}
			_, err := tenant.ChangeContract(Contract{Plan: plan}, off)
			check("contract", err)
			check("suspend", tenant.Suspend(ReasonFraud, off))
			_, err = tenant.ChangeContract(Contract{Plan: starter}, off)
			check("contract while suspended", err)
			check("reactivate", tenant.Reactivate(off))
			check("close", tenant.Close("end", off))
		}
		created := NewTenant(ids.NewV7(), "Acme", tenancy.KindSaaS, Contract{Plan: plan}, start)
		assertOn(t, created, "kiroku", start, false)
	}
}
