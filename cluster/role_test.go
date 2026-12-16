package cluster

import (
	"testing"
	"time"
)

func TestFindOriginsRoleRegionLoadAndDrain(t *testing.T) {
	n := NewNode(nil, Config{
		NodeID:  "edge-sh-1",
		Role:    "edge",
		Region:  "cn-shanghai",
		PeerTTL: 30 * time.Second,
	})
	now := time.Now().UTC()

	n.mu.Lock()
	n.peers["origin-bj"] = NodeInfo{NodeID: "origin-bj", Role: "origin", Region: "cn-beijing", Subscribers: 1, Paths: []string{"live/a"}, UpdatedAt: now}
	n.peers["edge-sh"] = NodeInfo{NodeID: "edge-sh", Role: "edge", Region: "cn-shanghai", Subscribers: 0, Paths: []string{"live/a"}, UpdatedAt: now}
	n.peers["relay-sh"] = NodeInfo{NodeID: "relay-sh", Role: "relay", Region: "cn-shanghai", Subscribers: 5, Paths: []string{"live/a"}, UpdatedAt: now}
	n.peers["origin-sh-busy"] = NodeInfo{NodeID: "origin-sh-busy", Role: "origin", Region: "cn-shanghai", Subscribers: 80, Paths: []string{"live/a"}, UpdatedAt: now}
	n.peers["origin-sh-idle"] = NodeInfo{NodeID: "origin-sh-idle", Role: "origin", Region: "cn-shanghai", Subscribers: 10, Paths: []string{"live/a"}, UpdatedAt: now}
	n.peers["origin-sh-draining"] = NodeInfo{NodeID: "origin-sh-draining", Role: "origin", Region: "cn-shanghai", Draining: true, Subscribers: 0, Paths: []string{"live/a"}, UpdatedAt: now}
	n.mu.Unlock()

	got := n.FindOrigins("live/a")
	if len(got) != 5 {
		t.Fatalf("expected 5 non-draining origins, got %d", len(got))
	}
	wantOrder := []string{"origin-sh-idle", "origin-sh-busy", "relay-sh", "edge-sh", "origin-bj"}
	for i, want := range wantOrder {
		if got[i].NodeID != want {
			t.Fatalf("pos %d: want %s, got %s (full=%v)", i, want, got[i].NodeID, got)
		}
	}

	// Verify draining toggle on self
	if n.Draining() {
		t.Fatal("expected draining=false by default")
	}
	n.SetDraining(true)
	if !n.Draining() || !n.SelfInfo().Draining {
		t.Fatal("expected draining=true after SetDraining(true)")
	}
}
