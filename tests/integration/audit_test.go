//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/auditfact"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-testkit/go/kafkatest"
	"github.com/twmb/franz-go/pkg/kgo"
)

const auditTopic = "kanri.audit.v1"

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

func (h *harness) readOneFact(action string) recordedFact {
	h.t.Helper()
	facts := h.readFacts(action)
	if len(facts) != 1 {
		h.t.Fatalf("%s facts = %d, want 1", action, len(facts))
	}
	return facts[0]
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

func checkOperator(t *testing.T, f recordedFact, label string, want auditfact.Operator) {
	t.Helper()
	if f.fact.Operator == nil || *f.fact.Operator != want {
		t.Fatalf("operator = %+v, want %+v", f.fact.Operator, want)
	}
	if f.fact.ActorLabel != label {
		t.Fatalf("actor label = %q, want %q", f.fact.ActorLabel, label)
	}
	if f.headers[cloudevent.HeaderActorID] != want.ID || f.headers[cloudevent.HeaderActorType] != cloudevent.ActorUser {
		t.Fatalf("actor headers = %v, want %s user", f.headers, want.ID)
	}
}

// TestOperatorActionGoesToTheTargetTenantTrail: a Kumi operator suspending a customer tenant leaves one
// kanri.audit.recorded.v1 fact in that tenant's trail, with the operator block and the actor headers, and the relay
// publishes it to kanri.audit.v1.
func TestOperatorActionGoesToTheTargetTenantTrail(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Audited")
	h.reconcile()
	path := "/kanri/v1/tenants/" + id.String()
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), map[string]any{"reason": "payment", "note": "invoice 42"}), 200, "")

	f := h.readOneFact("tenant.suspended")
	switch {
	case f.tenantID != id, f.typ != "kanri.audit.recorded.v1":
		t.Fatalf("fact in trail %s with type %s, want %s kanri.audit.recorded.v1", f.tenantID, f.typ, id)
	case f.fact.TargetType != "tenant", f.fact.TargetID != id.String(), f.fact.Result != auditfact.ResultSuccess:
		t.Fatalf("target or result = %+v", f.fact)
	case f.fact.Reason != "payment", f.fact.Version == 0, f.fact.Details["note"] != "invoice 42", f.fact.OccurredAt.IsZero():
		t.Fatalf("fact = %+v", f.fact)
	}
	checkOperator(t, f, ana.name, auditfact.Operator{ID: ana.subject, Role: auditfact.RoleKumiOperator, Reason: "payment", MFA: true})

	h.publish()
	record := h.findPublishedFact(f.id)
	if got := kafkatest.ReadHeader(record, cloudevent.HeaderTenantID); got != id.String() {
		t.Fatalf("published in trail %s, want %s", got, id)
	}
	if kafkatest.ReadHeader(record, cloudevent.HeaderType) != "kanri.audit.recorded.v1" || kafkatest.ReadHeader(record, cloudevent.HeaderActorID) != ana.subject {
		t.Fatalf("published headers = %v", kafkatest.ReadHeaders(record))
	}
	var published auditfact.Fact
	if err := json.Unmarshal(record.Value, &published); err != nil || published.Operator == nil || published.ActorLabel != ana.name {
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

// TestCloseApprovalCarriesTheApprover: the closing fact names the second operator as the one who approved, and the
// first one stays in its details.
func TestCloseApprovalCarriesTheApprover(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Closing")
	h.reconcile()
	path := "/kanri/v1/tenants/" + id.String()
	h.expect(h.send(ana.token(), "POST", path+"/close", newKey(), map[string]any{"reason": "contract ended"}), 202, "")
	h.expect(h.send(bruno.token(), "POST", path+"/close/approve", newKey(), nil), 200, "")

	requested := h.readOneFact("tenant.close_requested")
	checkOperator(t, requested, ana.name, auditfact.Operator{ID: ana.subject, Role: auditfact.RoleKumiOperator, Reason: "contract ended", MFA: true})
	closed := h.readOneFact("tenant.closed")
	if closed.tenantID != id || closed.fact.Details["requested_by"] != ana.subject {
		t.Fatalf("closed fact = %+v in trail %s", closed.fact, closed.tenantID)
	}
	checkOperator(t, closed, bruno.name, auditfact.Operator{ID: bruno.subject, Role: auditfact.RoleKumiOperator, Reason: "contract ended",
		MFA: true, ApprovedBy: bruno.subject})
}

// TestPlanChangesGoToThePlatformTrail: a plan has no target tenant, so its facts go to the platform tenant's trail,
// without the operator block, and Kanri has no audit_log table anymore.
func TestPlanChangesGoToThePlatformTrail(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	for _, action := range []string{"plan.created", "plan.version_created"} {
		f := h.readOneFact(action)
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

// TestRemovalBySystemHasTheSystemActor: the worker that removes a tenant after 90 days records it as the kanri job.
func TestRemovalBySystemHasTheSystemActor(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Removed")
	h.reconcile()
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close", newKey(), map[string]any{"reason": "end"}), 202, "")
	h.expect(h.send(bruno.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close/approve", newKey(), nil), 200, "")
	h.publish()
	h.clock.Advance(91 * 24 * time.Hour)
	h.publish()
	f := h.readOneFact("tenant.removed")
	if f.tenantID != id || f.fact.Operator != nil || f.fact.ActorLabel != "" || f.headers[cloudevent.HeaderActorID] != "kanri" || f.headers[cloudevent.HeaderActorType] != cloudevent.ActorSystem {
		t.Fatalf("removed fact = %+v %v in trail %s", f.fact, f.headers, f.tenantID)
	}
}
