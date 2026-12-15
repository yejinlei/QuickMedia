package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSQLiteStoreCRUD(t *testing.T) {
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(DriverSQLite, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	// Users
	u, err := st.CreateUser(ctx, "admin", "hash123", "admin")
	if err != nil || u.ID == 0 {
		t.Fatalf("create user: %v", err)
	}
	got, err := st.GetUserByUsername(ctx, "admin")
	if err != nil || got.Role != "admin" {
		t.Fatalf("get user: %v", err)
	}

	// Nodes
	n := &Node{Name: "node-1", Endpoint: "http://127.0.0.1:8080/", Region: "bj", Enabled: true}
	if err := st.CreateNode(ctx, n); err != nil || n.ID == 0 {
		t.Fatalf("create node: %v", err)
	}
	if n.Endpoint != "http://127.0.0.1:8080" {
		t.Fatalf("expected trimmed endpoint, got %q", n.Endpoint)
	}
	nodes, err := st.ListNodes(ctx)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("list nodes: %v (len=%d)", err, len(nodes))
	}

	// Metrics
	if err := st.InsertMetric(ctx, &MetricSnapshot{NodeID: n.ID, Online: true, ActivePaths: 3, TotalViewers: 42}); err != nil {
		t.Fatalf("insert metric: %v", err)
	}
	metrics, err := st.RecentMetrics(ctx, n.ID, 10)
	if err != nil || len(metrics) != 1 || metrics[0].TotalViewers != 42 {
		t.Fatalf("recent metrics: %v", err)
	}

	// Alerts & Audits
	if err := st.AddAlert(ctx, n.ID, n.Name, "warn", "high watermark"); err != nil {
		t.Fatalf("add alert: %v", err)
	}
	alerts, err := st.ListAlerts(ctx, 10)
	if err != nil || len(alerts) != 1 || alerts[0].Resolved {
		t.Fatalf("list alerts: %v", err)
	}
	if err := st.ResolveAlert(ctx, alerts[0].ID); err != nil {
		t.Fatalf("resolve alert: %v", err)
	}

	st.AddAudit(ctx, "admin", "node.create", "node-1", "test")
	audits, err := st.ListAudits(ctx, 10)
	if err != nil || len(audits) != 1 {
		t.Fatalf("list audits: %v", err)
	}
}
