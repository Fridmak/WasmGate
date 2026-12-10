package observe

import (
	"bytes"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// Tests for metrics.go: counter arithmetic, nil-safety and the Prometheus
// rendering, followed by the benchmark that prices the per-connection work.

func TestMetricsLifecycle(t *testing.T) {
	m := NewMetrics()

	m.Accept()
	m.Accept()
	m.Accept()
	m.AddBytes(1024)
	m.Close()
	m.Close()

	s := m.Snapshot()
	if s.ConnectionsAccepted != 3 || s.ConnectionsClosed != 2 || s.ConnectionsActive != 1 {
		t.Fatalf("connection counters: %+v", s)
	}
	if s.RelayedBytes != 1024 {
		t.Fatalf("bytes: %d, want 1024", s.RelayedBytes)
	}
}

func TestMetricsReloadAndVersion(t *testing.T) {
	m := NewMetrics()
	m.SetVersion(1)
	if s := m.Snapshot(); s.Reloads != 0 || s.ConfigVersion != 1 {
		t.Fatalf("after SetVersion: %+v", s)
	}
	m.Reload(5)
	if s := m.Snapshot(); s.Reloads != 1 || s.ConfigVersion != 5 {
		t.Fatalf("after Reload: %+v", s)
	}
}

// TestMetricsNilSafe: every mutator must tolerate a nil Metrics (tests and
// embeddings pass nil to disable metrics), and Snapshot must render zeros.
func TestMetricsNilSafe(t *testing.T) {
	var m *Metrics
	m.Accept()
	m.Close()
	m.RejectLimit()
	m.RejectRate()
	m.RejectPlugin()
	m.PluginDiscard()
	m.HeaderIncomplete()
	m.DialFail()
	m.UpstreamRetry()
	m.AddBytes(1)
	m.SetVersion(2)
	m.Reload(3)
	m.PluginAcceptVerdict(PluginAllow)
	m.PluginEventVerdict(PluginDeny)
	m.PluginCloseVerdict(PluginError)
	m.BudgetDenied("edge")
	m.LifetimeClose()
	m.RejectAccept()
	m.RetainListeners(nil)

	if s := m.Snapshot(); !reflect.DeepEqual(s, MetricsSnapshot{}) {
		t.Fatalf("nil Metrics snapshot: %+v, want zero", s)
	}
	var buf bytes.Buffer
	m.WritePrometheus(&buf, []UpstreamStat{{Server: "127.0.0.1:9001", Active: 2}})
	if !strings.Contains(buf.String(), "wasmgate_connections_accepted_total 0") {
		t.Fatalf("nil Metrics did not render zeros:\n%s", buf.String())
	}
}

// TestWritePrometheus checks the exposition format: the line for every metric
// the dashboards will query, plus the per-upstream gauge with its label.
func TestWritePrometheus(t *testing.T) {
	m := NewMetrics()
	m.Accept()
	m.AddBytes(42)

	var buf bytes.Buffer
	m.WritePrometheus(&buf, []UpstreamStat{
		{Server: "127.0.0.1:9001", Active: 2, Healthy: true},
		{Server: "127.0.0.1:9002", Active: 0, Healthy: false},
	})
	out := buf.String()

	for _, want := range []string{
		"# TYPE wasmgate_connections_accepted_total counter",
		"wasmgate_connections_accepted_total 1",
		"# TYPE wasmgate_connections_active gauge",
		"wasmgate_connections_active 1",
		"# TYPE wasmgate_relayed_bytes_total counter",
		"wasmgate_relayed_bytes_total 42",
		`wasmgate_upstream_active{server="127.0.0.1:9001"} 2`,
		`wasmgate_upstream_active{server="127.0.0.1:9002"} 0`,
		`wasmgate_upstream_healthy{server="127.0.0.1:9001"} 1`,
		`wasmgate_upstream_healthy{server="127.0.0.1:9002"} 0`,
		"# TYPE go_goroutines gauge",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestWritePrometheusEscapesLabel(t *testing.T) {
	var buf bytes.Buffer
	NewMetrics().WritePrometheus(&buf, []UpstreamStat{{Server: "a\"b\\c\nd:1", Active: 1}})
	want := `wasmgate_upstream_active{server="a\"b\\c\nd:1"} 1`
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("label not escaped once: want %s in\n%s", want, buf.String())
	}
}

func TestMetricsPluginPhasesAndLifetime(t *testing.T) {
	m := NewMetrics()
	m.PluginAcceptVerdict(PluginAllow)
	m.PluginAcceptVerdict(PluginDeny)
	m.PluginAcceptVerdict(PluginError)
	m.PluginEventVerdict(PluginAllow)
	m.PluginEventVerdict(PluginDeny)
	m.PluginEventVerdict(PluginError)
	m.PluginCloseVerdict(PluginAllow)
	m.PluginCloseVerdict(PluginError)
	m.BudgetDenied("edge")
	m.BudgetDenied("edge")
	m.BudgetDenied("api")
	m.LifetimeClose()
	m.RejectAccept()

	s := m.Snapshot()
	if s.PluginAcceptAllow != 1 || s.PluginAcceptDeny != 1 || s.PluginAcceptError != 1 {
		t.Fatalf("accept verdicts: %+v", s)
	}
	if s.PluginEventAllow != 1 || s.PluginEventDeny != 1 || s.PluginEventError != 1 {
		t.Fatalf("event verdicts: %+v", s)
	}
	if s.PluginCloseOK != 1 || s.PluginCloseError != 1 {
		t.Fatalf("close verdicts: %+v", s)
	}
	if s.BudgetDenied["edge"] != 2 || s.BudgetDenied["api"] != 1 {
		t.Fatalf("budget denied: %+v", s.BudgetDenied)
	}
	if s.ConnectionsLifetimeClosed != 1 || s.ConnectionsAcceptRejected != 1 {
		t.Fatalf("connection counters: %+v", s)
	}

	var buf bytes.Buffer
	m.WritePrometheus(&buf, nil)
	out := buf.String()
	for _, want := range []string{
		`wasmgate_plugin_verdicts_total{phase="on_accept",verdict="deny"} 1`,
		`wasmgate_plugin_verdicts_total{phase="on_event",verdict="error"} 1`,
		`wasmgate_plugin_verdicts_total{phase="on_close",verdict="ok"} 1`,
		`wasmgate_plugin_budget_denied_total{listener="edge"} 2`,
		"wasmgate_connections_lifetime_closed_total 1",
		"wasmgate_connections_accept_rejected_total 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	m.RetainListeners([]string{"edge"})
	if got := m.Snapshot().BudgetDenied; len(got) != 1 || got["edge"] != 2 {
		t.Fatalf("after RetainListeners: %+v", got)
	}
}

func TestMetricsHeaderIncomplete(t *testing.T) {
	m := NewMetrics()
	m.HeaderIncomplete()
	if s := m.Snapshot(); s.HeaderIncomplete != 1 {
		t.Fatalf("HeaderIncomplete = %d, want 1", s.HeaderIncomplete)
	}
	var buf bytes.Buffer
	m.WritePrometheus(&buf, nil)
	if !strings.Contains(buf.String(), "wasmgate_plugin_header_incomplete_total 1") {
		t.Fatalf("counter missing from\n%s", buf.String())
	}
}

func TestWritePrometheusBuildInfo(t *testing.T) {
	m := NewMetrics()
	m.SetBuildVersion("1.2.3")
	var buf bytes.Buffer
	m.WritePrometheus(&buf, nil)
	out := buf.String()
	if !strings.Contains(out, `wasmgate_build_info{version="1.2.3",go_version="`) {
		t.Fatalf("build info missing from\n%s", out)
	}
}

func TestBuildVersionIsRaceFree(_ *testing.T) {
	m := NewMetrics()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			m.SetBuildVersion("v1")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			var buf bytes.Buffer
			m.WritePrometheus(&buf, nil)
		}
	}()
	wg.Wait()
}

// BenchmarkMetricsConnection measures exactly what the data path adds per
// connection: accept bookkeeping, one bytes add per finished relay direction
// (two here), and close bookkeeping. Everything else in Metrics is cold path.
func BenchmarkMetricsConnection(b *testing.B) {
	m := NewMetrics()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		m.Accept()
		m.AddBytes(4096)
		m.AddBytes(1024)
		m.Close()
	}
}

// BenchmarkMetricsConnectionParallel is the same work when all P are finishing
// connections at once, so the counters' cache lines are genuinely shared — the
// number a flood of short connections actually pays.
func BenchmarkMetricsConnectionParallel(b *testing.B) {
	m := NewMetrics()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			m.Accept()
			m.AddBytes(4096)
			m.Close()
		}
	})
}
