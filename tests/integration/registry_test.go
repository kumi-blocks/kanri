//go:build integration

package integration

import (
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// readCheckpoints reads every heartbeat in the topic, oldest first.
func (h *harness) readCheckpoints() []registry.Checkpoint {
	h.t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker.Seeds...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{h.name: {0: kgo.NewOffset().AtStart()}}))
	if err != nil {
		h.t.Fatal(err)
	}
	defer client.Close()
	ends, err := kadm.NewClient(client).ListEndOffsets(h.ctx, h.name)
	if err != nil {
		h.t.Fatal(err)
	}
	end, _ := ends.Lookup(h.name, 0)
	var out []registry.Checkpoint
	for read := int64(0); read < end.Offset; {
		fetches := client.PollFetches(h.ctx)
		if err := fetches.Err0(); err != nil {
			h.t.Fatal(err)
		}
		fetches.EachRecord(func(r *kgo.Record) {
			read = r.Offset + 1
			if string(r.Key) == registry.CheckpointKey {
				c, err := registry.ParseCheckpoint(r.Value)
				if err != nil {
					h.t.Fatal(err)
				}
				out = append(out, c)
			}
		})
	}
	return out
}

// TestCheckpointDigestMatchesWhatProductsRead checks the heartbeat against the registry a product builds from the
// same topic: same count, same digest.
func TestCheckpointDigestMatchesWhatProductsRead(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	a, b := h.createTenant("A"), h.createTenant("B")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants/"+a.String()+"/suspend", newKey(), map[string]any{"reason": "fraud"}), 409, "KANRI-0002")
	h.publish()
	reg := h.startFeed()
	h.waitForStatus(reg, a, "provisioning")
	h.waitForStatus(reg, b, "provisioning")

	checkpoints := h.readCheckpoints()
	if len(checkpoints) == 0 {
		t.Fatal("no checkpoint in the topic")
	}
	last := checkpoints[len(checkpoints)-1]
	if last.Tenants != 2 || !reg.Matches(last) {
		count, digest := reg.ReadDigest()
		t.Fatalf("checkpoint %+v, registry has %d tenants digest %s", last, count, registry.FormatDigest(digest))
	}

	h.reconcile()
	h.publish()
	h.waitForStatus(reg, a, "active")
	checkpoints = h.readCheckpoints()
	if last = checkpoints[len(checkpoints)-1]; !reg.Matches(last) {
		t.Fatalf("checkpoint %+v does not match the registry after activation", last)
	}
}

// TestTopicAuditRepublishesAfterTheTopicIsLost deletes kanri.tenant.v1 and creates it empty again: the audit of the
// worker publishes every live tenant again, and a product that starts then sees them all.
func TestTopicAuditRepublishesAfterTheTopicIsLost(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	a, b := h.createTenant("A"), h.createTenant("B")
	h.publish()
	out, err := h.worker.Audit.Execute(h.ctx)
	if err != nil || out.Republished != 0 {
		t.Fatalf("audit of a healthy topic = %+v %v", out, err)
	}

	admin := kadm.NewClient(h.producer)
	if _, err = admin.DeleteTopics(h.ctx, h.name); err != nil {
		t.Fatal(err)
	}
	h.eventually("topic deleted", func() bool {
		topics, listErr := admin.ListTopics(h.ctx, h.name)
		return listErr == nil && !topics.Has(h.name)
	})
	h.eventually("topic created again", func() bool { return h.topic.EnsureTopic(h.ctx) == nil })

	out, err = h.worker.Audit.Execute(h.ctx)
	if err != nil || out.Republished != 2 {
		t.Fatalf("audit after the loss = %+v %v, want 2 republished", out, err)
	}
	h.publish()
	reg := h.startFeed()
	h.waitForStatus(reg, a, "provisioning")
	h.waitForStatus(reg, b, "provisioning")
	checkpoints := h.readCheckpoints()
	if len(checkpoints) == 0 || !reg.Matches(checkpoints[len(checkpoints)-1]) {
		t.Fatalf("checkpoints after the republish = %+v", checkpoints)
	}

	h.expect(h.send(ana.token(), "POST", "/kanri/v1/registry/republish", newKey(), nil), 200, "")
	if n := h.countRows(`SELECT count(*) FROM outbox WHERE event_type = 'kanri.tenant.republished.v1'`); n != 4 {
		t.Fatalf("republished events = %d, want 4", n)
	}
	h.checkDeclaredCodes()
}

// TestAuditTombstonesARemovedTenantStillInTheTopic covers a tombstone lost with the topic: the tenant was removed in
// the database, a republish from an old backup brings it back, and the audit sends the tombstone again.
func TestAuditTombstonesARemovedTenantStillInTheTopic(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Gone")
	h.reconcile()
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close", newKey(), map[string]any{"reason": "end"}), 202, "")
	h.expect(h.send(bruno.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close/approve", newKey(), nil), 200, "")
	h.publish()
	h.clock.Advance(91 * 24 * time.Hour)
	h.publish()
	if n := h.countRows(`SELECT count(*) FROM tenants WHERE removed_at IS NOT NULL AND published_version = version`); n != 1 {
		t.Fatalf("removed tenants = %d, want 1 with every event published", n)
	}

	stale := registry.Record{TenantID: id, Version: 1, Status: "active", UpdatedAt: h.clock.Now()}
	if err := h.producer.ProduceSync(h.ctx, buildStaleRecord(t, h.name, stale)).FirstErr(); err != nil {
		t.Fatal(err)
	}
	out, err := h.worker.Audit.Execute(h.ctx)
	if err != nil || out.Tombstoned != 1 {
		t.Fatalf("audit = %+v %v, want 1 tombstone", out, err)
	}
	reg := h.startFeed()
	if _, ok := reg.Lookup(id); ok {
		t.Fatal("removed tenant still in the registry")
	}
}

// TestQuarantinedEventDoesNotHoldTheCheckpoint: a message the relay gave up on stays out of the digest, which still
// matches the topic, and the heartbeat keeps going.
func TestQuarantinedEventDoesNotHoldTheCheckpoint(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	a := h.createTenant("A")
	h.publish()
	before := len(h.readCheckpoints())

	b := h.createTenant("B")
	if _, err := h.pool.Exec(h.ctx, `UPDATE outbox SET attempts = 20, last_error = 'broker refused' WHERE published_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	h.publish()
	checkpoints := h.readCheckpoints()
	if len(checkpoints) != before+1 || checkpoints[len(checkpoints)-1].Tenants != 1 {
		t.Fatalf("checkpoints = %+v, want one more with only tenant A", checkpoints)
	}
	reg := h.startFeed()
	h.waitForStatus(reg, a, "provisioning")
	if _, ok := reg.Lookup(b); ok || !reg.Matches(checkpoints[len(checkpoints)-1]) {
		t.Fatalf("registry has B %v, or does not match the checkpoint", ok)
	}
}
