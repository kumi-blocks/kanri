package domain

import (
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
)

const (
	// SwitchDelay is how long a switch waits to take effect, longer than a registry takes to be called stale (90 s), so
	// every consumer that is up to date knows it before (ADR 41 section 3).
	SwitchDelay = 2 * time.Minute
	// WindowRetention is how long a closed window stays in the record; the topics keep events for 7 days.
	WindowRetention = 30 * 24 * time.Hour
	// MaxWindows bounds the record of one tenant. A record too big for the topic would stay unpublished and hold the
	// heartbeat of every tenant.
	MaxWindows = 100
)

// ExtensionState is one extension at an instant. EffectiveAt is when Desired takes over, only while the two differ.
type ExtensionState struct {
	Name           string           `json:"name"`
	Enabled        bool             `json:"enabled"`
	Desired        bool             `json:"desired"`
	EffectiveAt    *time.Time       `json:"effective_at"`
	AlwaysOn       bool             `json:"always_on"`
	ResourceLimits map[string]int64 `json:"resource_limits"`
}

func buildAlwaysOn() registry.Extension {
	return registry.Extension{ResourceLimits: map[string]int64{}, AlwaysOn: true}
}

// limitExtensions puts the limits of a contract on the extensions and keeps the switch of each one as it is.
func (t Tenant) limitExtensions(terms map[string]commercial.ExtensionTerms) map[string]registry.Extension {
	out := make(map[string]registry.Extension, len(terms))
	for name, limit := range terms {
		extension := t.Extensions[name]
		extension.Rate, extension.ResourceLimits = limit.Rate, limit.ResourceLimits
		out[name] = extension
	}
	return out
}

// startExtensions is the default of a new tenant: the trail on, and Nagare off, since there is nothing to deliver
// before a subscription. An installation of the customer has no switch: installed is on.
func (t *Tenant) startExtensions(now time.Time) {
	for name, extension := range t.Extensions {
		switch {
		case t.Kind == tenancy.KindBYOC:
			extension.AlwaysOn = true
		case name == commercial.ExtensionKiroku:
			extension.Windows = []registry.Window{{From: now}}
		default:
			extension.Windows = []registry.Window{}
		}
		t.Extensions[name] = extension
	}
}

func isDesired(e registry.Extension) bool {
	return e.AlwaysOn || (len(e.Windows) > 0 && e.Windows[len(e.Windows)-1].To == nil)
}

func ValidateSwitchReason(reason string) error {
	if n := strings.TrimSpace(reason); n == "" || len(n) > 500 {
		return errs.New(errs.InvalidField, "reason must have 1 to 500 characters")
	}
	return nil
}

// SwitchExtension turns an extension on or off SwitchDelay from now, and reports whether anything changed: asking for
// what already holds, or is already on its way, changes nothing. Turning on again before the closing takes effect
// opens another window after it, because a consumer may already have applied the closing.
func (t *Tenant) SwitchExtension(name string, enabled bool, now time.Time) (bool, error) {
	if t.Kind != tenancy.KindSaaS {
		return false, errs.Newf(ErrTenantKindNotSupported, "the extensions of a %s tenant are always on", t.Kind)
	}
	extension, ok := t.Extensions[name]
	if !ok {
		return false, errs.Newf(errs.InvalidField, "extension %q must be one of %s", name, strings.Join(commercial.Extensions, ", "))
	}
	if t.Status != tenancy.StatusActive {
		return false, invalidTransition(*t, "switch an extension of")
	}
	if isDesired(extension) == enabled {
		return false, nil
	}
	windows := pruneWindows(extension.Windows, now)
	effective := now.Add(SwitchDelay)
	if enabled {
		if len(windows) >= MaxWindows {
			return false, errs.Newf(errs.QuotaExceeded, "%s was switched too many times in the last 30 days", name)
		}
		if len(windows) > 0 {
			effective = readLater(effective, *windows[len(windows)-1].To)
		}
		windows = append(windows, registry.Window{From: effective})
	} else {
		last := &windows[len(windows)-1]
		effective = readLater(effective, last.From)
		last.To = &effective
	}
	extension.Windows = windows
	t.Extensions[name] = extension
	t.bump(now)
	return true, nil
}

func readLater(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// pruneWindows drops the windows closed for more than WindowRetention, but never the last one.
func pruneWindows(windows []registry.Window, now time.Time) []registry.Window {
	last := len(windows) - 1
	out := make([]registry.Window, 0, len(windows)+1)
	for i, w := range windows {
		if i == last || w.To == nil || now.Sub(*w.To) <= WindowRetention {
			out = append(out, w)
		}
	}
	return out
}

func (t Tenant) DescribeExtension(name string, now time.Time) ExtensionState {
	extension := t.Extensions[name]
	state := ExtensionState{Name: name, Enabled: extension.IsOn(now), Desired: isDesired(extension), AlwaysOn: extension.AlwaysOn,
		ResourceLimits: extension.ResourceLimits}
	if state.Enabled != state.Desired {
		state.EffectiveAt = t.FindSwitchTime(name)
	}
	return state
}

// FindSwitchTime is when the last switch of the customer takes, or took, effect.
func (t Tenant) FindSwitchTime(name string) *time.Time {
	windows := t.Extensions[name].Windows
	if len(windows) == 0 {
		return nil
	}
	last := windows[len(windows)-1]
	if last.To != nil {
		return last.To
	}
	return &last.From
}
