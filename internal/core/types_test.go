package core

import (
	"testing"
	"time"
)

func float64Ptr(v float64) *float64 { return &v }

func TestUsageSnapshotDeepClone(t *testing.T) {
	original := UsageSnapshot{
		ProviderID: "test",
		AccountID:  "acct1",
		Status:     StatusOK,
		Metrics: map[string]Metric{
			"rpm": {Limit: float64Ptr(100), Remaining: float64Ptr(80), Used: float64Ptr(20), Unit: "requests", Window: "1m"},
			"tpm": {Limit: float64Ptr(10000), Used: float64Ptr(500), Unit: "tokens", Window: "1m"},
		},
		Resets:      map[string]time.Time{"rpm": time.Now()},
		Attributes:  map[string]string{"plan": "pro"},
		Diagnostics: map[string]string{"note": "ok"},
	}

	clone := original.DeepClone()

	clone.Metrics["new_key"] = Metric{Unit: "test"}
	*clone.Metrics["rpm"].Used = 999
	clone.Attributes["plan"] = "free"
	clone.Diagnostics["note"] = "changed"

	if len(original.Metrics) != 2 {
		t.Fatalf("original metrics count = %d, want 2", len(original.Metrics))
	}
	if _, ok := original.Metrics["new_key"]; ok {
		t.Fatal("original should not have new_key")
	}
	if *original.Metrics["rpm"].Used != 20 {
		t.Fatalf("original rpm.Used = %v, want 20", *original.Metrics["rpm"].Used)
	}
	if original.Attributes["plan"] != "pro" {
		t.Fatalf("original plan = %q, want pro", original.Attributes["plan"])
	}
	if original.Diagnostics["note"] != "ok" {
		t.Fatalf("original note = %q, want ok", original.Diagnostics["note"])
	}
}

func TestDeepCloneSnapshots(t *testing.T) {
	snaps := map[string]UsageSnapshot{
		"a": {
			ProviderID: "test",
			Metrics:    map[string]Metric{"rpm": {Used: float64Ptr(10), Unit: "requests"}},
		},
	}

	cloned := DeepCloneSnapshots(snaps)
	cloned["b"] = UsageSnapshot{ProviderID: "new"}
	*cloned["a"].Metrics["rpm"].Used = 999

	if len(snaps) != 1 {
		t.Fatalf("original map len = %d, want 1", len(snaps))
	}
	if *snaps["a"].Metrics["rpm"].Used != 10 {
		t.Fatalf("original rpm.Used = %v, want 10", *snaps["a"].Metrics["rpm"].Used)
	}
}

func TestDeepCloneSnapshotsNil(t *testing.T) {
	if got := DeepCloneSnapshots(nil); got != nil {
		t.Fatalf("DeepCloneSnapshots(nil) = %v, want nil", got)
	}
}

func TestMetricUsedPercent(t *testing.T) {
	limit, remaining, used := 100.0, 60.0, 40.0

	if got := (Metric{Limit: &limit, Remaining: &remaining}).UsedPercent(); got != 40 {
		t.Fatalf("remaining form = %v, want 40", got)
	}
	if got := (Metric{Limit: &limit, Used: &used}).UsedPercent(); got != 40 {
		t.Fatalf("used form = %v, want 40", got)
	}
	if got := (Metric{Unit: "%", Remaining: &remaining}).UsedPercent(); got != 40 {
		t.Fatalf("unit %% remaining = %v, want 40", got)
	}
	if got := (Metric{Unit: "%", Used: &used}).UsedPercent(); got != 40 {
		t.Fatalf("unit %% used = %v, want 40", got)
	}
	if got := (Metric{}).UsedPercent(); got != -1 {
		t.Fatalf("empty = %v, want -1", got)
	}
}
