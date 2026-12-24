//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/auditfact"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-testkit/go/kafkatest"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
)

const (
	auditTopic = "kanri.audit.v1"
	// requestIP is the address httptest gives to every request.
	requestIP = "192.0.2.1"
)

type recordedFact struct {
	id       ids.UUID
	tenantID ids.UUID
	typ      string
	headers  map[string]string
	fact     auditfact.Fact
}

// readFacts reads the audit facts of one action from the outbox.
func (h *harness) readFacts(action string) []recordedFact {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `SELECT id, tenant_id, event_type, headers, payload FROM outbox
WHERE topic = $1 AND convert_from(payload, 'UTF8')::jsonb->>'action' = $2 ORDER BY created_at, id`, auditTopic, action)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []recordedFact
	for rows.Next() {
		var f recordedFact
		var payload []byte
		if err = rows.Scan(&f.id, &f.tenantID, &f.typ, &f.headers, &payload); err != nil {
			h.t.Fatal(err)
		}
		if f.fact, err = auditfact.ParseFact(payload); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, f)
	}
	if err = rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// readFact reads the only fact of an action in one trail.
func (h *harness) readFact(trail ids.UUID, action string) recordedFact {
	h.t.Helper()
	facts := h.readFacts(action)
	facts = slices.DeleteFunc(facts, func(f recordedFact) bool { return f.tenantID != trail })
	if len(facts) != 1 {
		h.t.Fatalf("%s facts in trail %s = %d, want 1", action, trail, len(facts))
	}
	return facts[0]
}

// readOperatorFact checks that the act of an operator is in the trail of the tenant and in the platform's, the same but
// for the id and for the name of the operator, which only the platform's has, and answers the one of the tenant.
func (h *harness) readOperatorFact(id ids.UUID, action string) recordedFact {
	h.t.Helper()
	own, platform := h.readFact(id, action), h.readFact(platformTenant, action)
	if own.id == platform.id || own.fact.ID == platform.fact.ID {
		h.t.Fatalf("%s has the same id in both trails", action)
	}
	if platform.fact.ActorLabel == "" {
		h.t.Fatalf("%s: the trail of the platform does not name the operator", action)
	}
	copied := platform.fact
	copied.ID, copied.ActorLabel = own.fact.ID, ""
	if !reflect.DeepEqual(copied, own.fact) || own.fact.Operator == nil {
		h.t.Fatalf("%s: trail of the tenant has %+v, platform's has %+v", action, own.fact, platform.fact)
	}
	return own
}

// findPublishedFact reads kanri.audit.v1 from the start until the record of the fact, published by the relay.
func (h *harness) findPublishedFact(id ids.UUID) *kgo.Record {
	h.t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker.Seeds...), kgo.ConsumeTopics(auditTopic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		h.t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer cancel()
	for {
		fetches := client.PollFetches(ctx)
		if ctx.Err() != nil {
			h.t.Fatalf("fact %s not published to %s", id, auditTopic)
		}
		for _, record := range fetches.Records() {
			if kafkatest.ReadHeader(record, cloudevent.HeaderID) == id.String() {
				return record
			}
		}
	}
}

// checkOperator wants the operator in the trail of a customer by the id alone (ADR 27).
func checkOperator(t *testing.T, f recordedFact, want auditfact.Operator) {
	t.Helper()
	if f.fact.Operator == nil || *f.fact.Operator != want {
		t.Fatalf("operator = %+v, want %+v", f.fact.Operator, want)
	}
	if f.fact.ActorLabel != "" {
		t.Fatalf("the customer sees the name of the operator: %q", f.fact.ActorLabel)
	}
	if f.headers[cloudevent.HeaderActorID] != want.ID || f.headers[cloudevent.HeaderActorType] != cloudevent.ActorUser {
		t.Fatalf("actor headers = %v, want %s user", f.headers, want.ID)
	}
}

// TestTheTenantEventNamesItsActorAndItsTrace: what a request changed carries who asked and the trace of the request, and
// what the worker changed carries the job.
func TestTheTenantEventNamesItsActorAndItsTrace(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Traced")
	h.reconcile()
	const traceID = "0af7651916cd43dd8448eb211c80319c"
	untraced := h.ctx
	h.ctx = propagation.TraceContext{}.Extract(h.ctx, propagation.MapCarrier{"traceparent": "00-" + traceID + "-b7ad6b7169203331-01"})
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/suspend", newKey(), map[string]any{"reason": "payment"}), 200, "")
	h.ctx = untraced

	for event, want := range map[string]struct{ actorID, actorType, traceID string }{
		"kanri.tenant.suspended.v1": {ana.subject, cloudevent.ActorUser, traceID},
		"kanri.tenant.activated.v1": {"kanri", cloudevent.ActorSystem, ""},
	} {
		var headers map[string]string
		if err := h.pool.QueryRow(h.ctx, `SELECT headers FROM outbox WHERE tenant_id = $1 AND topic = $2 AND event_type = $3`, id, h.name, event).
			Scan(&headers); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		if headers[cloudevent.HeaderActorID] != want.actorID || headers[cloudevent.HeaderActorType] != want.actorType ||
			!strings.Contains(headers["traceparent"], want.traceID) {
			t.Errorf("%s: headers = %v, want %+v", event, headers, want)
		}
	}
}

// TestOperatorActionGoesToBothTrails: a Kumi operator suspending a customer tenant leaves one
// kanri.audit.recorded.v1 fact in that tenant's trail and one in the platform's, with the operator block and the actor headers, and the relay
// publishes it to kanri.audit.v1.
func TestOperatorActionGoesToBothTrails(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Audited")
	h.reconcile()
	path := "/kanri/v1/tenants/" + id.String()
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), map[string]any{"reason": "payment", "note": "invoice 42"}), 200, "")

	f := h.readOperatorFact(id, "tenant.suspended")
	switch {
	case f.tenantID != id, f.typ != "kanri.audit.recorded.v1":
		t.Fatalf("fact in trail %s with type %s, want %s kanri.audit.recorded.v1", f.tenantID, f.typ, id)
	case f.fact.TargetType != "tenant", f.fact.TargetID != id.String(), f.fact.Result != auditfact.ResultSuccess:
		t.Fatalf("target or result = %+v", f.fact)
	case f.fact.ClientIP != requestIP:
		t.Fatalf("address of the caller = %q, want %q", f.fact.ClientIP, requestIP)
	case f.fact.Reason != "payment", f.fact.Version == 0, f.fact.Details["note"] != "invoice 42", f.fact.OccurredAt.IsZero():
		t.Fatalf("fact = %+v", f.fact)
	}
	checkOperator(t, f, auditfact.Operator{ID: ana.subject, Role: auditfact.RoleKumiOperator, Reason: "payment", MFA: true})

	h.publish()
	if copied := h.findPublishedFact(h.readFact(platformTenant, "tenant.suspended").id); kafkatest.ReadHeader(copied, cloudevent.HeaderTenantID) != platformTenant.String() {
		t.Fatalf("headers in the platform trail = %v", kafkatest.ReadHeaders(copied))
	}
	record := h.findPublishedFact(f.id)
	if got := kafkatest.ReadHeader(record, cloudevent.HeaderTenantID); got != id.String() {
		t.Fatalf("published in trail %s, want %s", got, id)
	}
	if kafkatest.ReadHeader(record, cloudevent.HeaderType) != "kanri.audit.recorded.v1" || kafkatest.ReadHeader(record, cloudevent.HeaderActorID) != ana.subject {
		t.Fatalf("published headers = %v", kafkatest.ReadHeaders(record))
	}
	var published auditfact.Fact
	if err := json.Unmarshal(record.Value, &published); err != nil || published.Operator == nil || published.ActorLabel != "" {
		t.Fatalf("published fact = %s %v", record.Value, err)
	}
	var raw struct {
		Operator map[string]any `json:"operator"`
	}
	if err := json.Unmarshal(record.Value, &raw); err != nil || raw.Operator["name"] != nil {
		t.Fatalf("published operator has a name: %s %v", record.Value, err)
	}
	if n := h.countRows(`SELECT count(*) FROM outbox WHERE published_at IS NULL`); n != 0 {
		t.Fatalf("unpublished outbox rows = %d, want 0", n)
	}
}

// TestPlanChangesGoToThePlatformTrail: a plan has no target tenant, so its facts go to the platform tenant's trail,
// without the operator block, and Kanri has no audit_log table anymore.
func TestPlanChangesGoToThePlatformTrail(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	for _, action := range []string{"plan.created", "plan.version_created"} {
		f := h.readFact(platformTenant, action)
		if f.tenantID != platformTenant || f.fact.TargetType != "plan" || f.fact.TargetID != "starter" || f.fact.Operator != nil {
			t.Fatalf("%s fact = %+v in trail %s", action, f.fact, f.tenantID)
		}
		if f.headers[cloudevent.HeaderActorID] != ana.subject || f.fact.ActorLabel != ana.name {
			t.Fatalf("%s headers = %v, label %q", action, f.headers, f.fact.ActorLabel)
		}
	}
	if n := h.countRows(`SELECT count(*) FROM pg_tables WHERE tablename = 'audit_log'`); n != 0 {
		t.Fatalf("audit_log tables = %d, want 0", n)
	}
}
