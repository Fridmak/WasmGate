package runtime

import (
	"net"
	"testing"
	"time"
	"wasmgate/internal/config"
	"wasmgate/internal/config/configtest"
	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/session"
)

func TestV3L7ModulesRejected(t *testing.T) {
	backend := startEcho(t)
	for _, mode := range []string{"", config.DataModeOnce, config.DataModeStream, config.DataModeHeaders} {
		t.Run("mode="+mode, func(t *testing.T) {
			cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
				lc.Plugin = config.PluginConfig{
					Wasm:           wasmOnHeadersDenyX(),
					DataMode:       mode,
					Timeout:        time.Second,
					MaxHeaderBytes: 1024,
					InspectTimeout: time.Second,
				}
			}))
			if _, err := NewChecked(cfg); err == nil {
				t.Fatal("ABI v3 L7 module was accepted")
			}
		})
	}
}

func TestV4L4ModuleAccepted(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{Wasm: v4Lifecycle(0), Timeout: time.Second}
	}))
	rt, err := NewChecked(cfg)
	if err != nil {
		t.Fatalf("NewChecked: %v", err)
	}
	rl := rt.Load().listeners["edge"]
	if rl.PluginV4 == nil {
		t.Fatal("v4 L4 listener did not resolve an engine")
	}
}

func TestV3L4ModuleRejected(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{Wasm: legacyOnAcceptModule(), Timeout: time.Second}
	}))
	if _, err := NewChecked(cfg); err == nil {
		t.Fatal("ABI v3 L4 module was accepted")
	}
}

func legacyOnAcceptModule() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x08, 0x01, 0x60, 0x03, 0x7e, 0x7e, 0x7f, 0x01, 0x7f,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x0d, 0x01, 0x09, 'o', 'n', '_', 'a', 'c', 'c', 'e', 'p', 't', 0x00, 0x00,
		0x0a, 0x06, 0x01, 0x04, 0x00, 0x41, 0x00, 0x0b,
	}
}

func TestV4OpaqueModesResolveEngine(t *testing.T) {
	backend := startEcho(t)
	for _, mode := range []string{config.DataModeOnce, config.DataModeStream} {
		t.Run(mode, func(t *testing.T) {
			var routePools []string
			if mode == config.DataModeOnce {
				routePools = []string{"web"}
			}
			cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
				lc.Plugin = config.PluginConfig{
					Wasm:       v4Verdict(0),
					DataMode:   mode,
					Timeout:    time.Second,
					RoutePools: routePools,
				}
			}))
			rt, err := NewChecked(cfg)
			if err != nil {
				t.Fatalf("NewChecked: %v", err)
			}
			rl := rt.Load().listeners["edge"]
			if rl.PluginV4 == nil {
				t.Fatalf("mode %s did not resolve an engine", mode)
			}
		})
	}
}

func TestV4StreamRejectsRoutePools(t *testing.T) {
	backend := startEcho(t)
	cfg := edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:       v4Verdict(0),
			DataMode:   config.DataModeStream,
			RoutePools: []string{"web"},
		}
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("stream mode accepted route_pools")
	}
}

// TestResolveHTTPPipeline covers the http-only keys at resolution time. Config
// validation has the same table, but a programmatic configuration can reach
// the registry without it, and the registry must still fail fast.
func TestResolveHTTPPipeline(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*config.PluginConfig)
		head    session.HeadPolicy
		scope   session.StateScope
		model   session.StateModel
		routes  int
		wantErr bool
	}{
		{name: "defaults", head: session.HeadFirst, scope: session.ScopeMessage, model: session.StateEnvelope},
		{name: "each", mutate: func(pc *config.PluginConfig) { pc.HeadPolicy = config.HeadPolicyEach }, head: session.HeadEach, scope: session.ScopeMessage, model: session.StateEnvelope},
		{name: "connection", mutate: func(pc *config.PluginConfig) { pc.StateScope = config.StateScopeConnection }, head: session.HeadFirst, scope: session.ScopeConnection, model: session.StateEnvelope},
		{name: "pinned", mutate: func(pc *config.PluginConfig) {
			pc.StateScope = config.StateScopeConnection
			pc.StateModel = config.StateModelPinned
		}, head: session.HeadFirst, scope: session.ScopeConnection, model: session.StatePinned},
		{name: "routes first", mutate: func(pc *config.PluginConfig) { pc.RoutePools = []string{"web"} }, routes: 1, head: session.HeadFirst, scope: session.ScopeMessage, model: session.StateEnvelope},
		{name: "routes each", mutate: func(pc *config.PluginConfig) {
			pc.HeadPolicy = config.HeadPolicyEach
			pc.RoutePools = []string{"web"}
		}, wantErr: true},
		{name: "pinned message", mutate: func(pc *config.PluginConfig) { pc.StateModel = config.StateModelPinned }, wantErr: true},
		{name: "unknown head", mutate: func(pc *config.PluginConfig) { pc.HeadPolicy = "some" }, wantErr: true},
		{name: "unknown scope", mutate: func(pc *config.PluginConfig) { pc.StateScope = "forever" }, wantErr: true},
		{name: "unknown model", mutate: func(pc *config.PluginConfig) { pc.StateModel = "shared" }, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			if tc.mutate != nil {
				tc.mutate(&pc)
			}
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if pipeline.Mode != PluginHTTP || pipeline.HeadPolicy != tc.head ||
				pipeline.StateScope != tc.scope || pipeline.StateModel != tc.model {
				t.Fatalf("pipeline = %+v, want head=%d scope=%d model=%d", pipeline, tc.head, tc.scope, tc.model)
			}
			if opts.RoutePools != tc.routes {
				t.Fatalf("route pools = %d, want %d", opts.RoutePools, tc.routes)
			}
		})
	}
}

// TestPipelineSession pins the routing rule that decides between the one-head
// path and the per-message session. The one-head entry point can dispatch a
// request head only, so any pipeline that needs the response direction must
// run the session even when head_policy is first.
func TestPipelineSession(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.PluginConfig)
		want   bool
	}{
		{name: "headers without body", mutate: func(pc *config.PluginConfig) { pc.DataMode = config.DataModeHeaders }, want: false},
		{name: "http first without body", want: false},
		{name: "http first request body", mutate: func(pc *config.PluginConfig) { pc.BodyPolicy = config.BodyPolicyRequest }, want: true},
		{name: "http first response body", mutate: func(pc *config.PluginConfig) { pc.BodyPolicy = config.BodyPolicyResponse }, want: true},
		{name: "http first both bodies", mutate: func(pc *config.PluginConfig) { pc.BodyPolicy = config.BodyPolicyBoth }, want: true},
		{name: "http first sse events", mutate: func(pc *config.PluginConfig) { pc.SSE = config.SSEEvents }, want: true},
		{name: "http first sse with response body", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyResponse
			pc.SSE = config.SSEEvents
		}, want: true},
		{name: "http each", mutate: func(pc *config.PluginConfig) { pc.HeadPolicy = config.HeadPolicyEach }, want: true},
		{name: "http buffered response body", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyResponse
			pc.BodyMode = config.BodyModeBuffered
		}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			if tc.mutate != nil {
				tc.mutate(&pc)
			}
			pipeline, _, err := resolvePluginPlan(pc)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if got := pipeline.Session(); got != tc.want {
				t.Fatalf("Session() = %v, want %v (pipeline %+v)", got, tc.want, pipeline)
			}
		})
	}
}

// TestV4FeatureMatrix documents the production mapping from every data-plane
// mode to one ABI v4 plan. This is intentionally a snapshot-level test: the
// proxy must reject an unsupported combination before serving a connection.
func TestV4FeatureMatrix(t *testing.T) {
	backend := startEcho(t)
	for _, tc := range []struct {
		name, mode, body string
		plan             abi4.Plan
		pipeline         PluginMode
		caps             uint64
	}{
		{"lifecycle", "", "", abi4.InspectLifecycle, PluginLifecycle, 0},
		{"once", config.DataModeOnce, "", abi4.InspectOpaqueStream, PluginOnce, 0},
		{"stream", config.DataModeStream, "", abi4.InspectOpaqueStream, PluginStream, 0},
		{"headers", config.DataModeHeaders, "", abi4.InspectRequestHeaders, PluginHeaders, 0},
		{"request-body", config.DataModeHeaders, config.BodyPolicyRequest,
			abi4.InspectRequestHeaders | abi4.InspectRequestBody, PluginHeaders, 0},
		{"response-body", config.DataModeHeaders, config.BodyPolicyResponse,
			abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody, PluginHeaders, 0},
		{"both-body", config.DataModeHeaders, config.BodyPolicyBoth,
			abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody, PluginHeaders, 0},
		{"http", config.DataModeHTTP, "", abi4.InspectRequestHeaders, PluginHTTP, 0},
		{"http-request-body", config.DataModeHTTP, config.BodyPolicyRequest,
			abi4.InspectRequestHeaders | abi4.InspectRequestBody, PluginHTTP, 0},
		{"http-response-body", config.DataModeHTTP, config.BodyPolicyResponse,
			abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody, PluginHTTP, 0},
		{"http-both-body", config.DataModeHTTP, config.BodyPolicyBoth,
			abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody, PluginHTTP, 0},
		{"http-buffered", config.DataModeHTTP, config.BodyPolicyBoth,
			abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody | abi4.InspectBodyReplace, PluginHTTP, uint64(abi4.CapBodyReplace)},
		{"http-chunked", config.DataModeHTTP, "",
			abi4.InspectRequestHeaders, PluginHTTP, 0},
		{"http-sse", config.DataModeHTTP, config.BodyPolicyResponse,
			abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectSSEEvents, PluginHTTP, uint64(abi4.CapSSEEvents)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
				wasm := v4Verdict(0)
				if tc.pipeline == PluginLifecycle {
					wasm = v4Lifecycle(0)
				}
				if tc.caps != 0 {
					wasm = v4BufferedModule([]byte{0x00, 0x42, 0x00, 0x0b}, 0x47|tc.caps)
				}
				lc.Plugin = config.PluginConfig{Wasm: wasm, DataMode: tc.mode, BodyPolicy: tc.body, Timeout: time.Second}
				if tc.name == "http-buffered" {
					lc.Plugin.BodyMode = config.BodyModeBuffered
					lc.Plugin.MaxBufferedBody = 1
				}
				if tc.name == "http-chunked" {
					lc.Plugin.Chunked = config.ChunkedDecode
				}
				if tc.name == "http-sse" {
					lc.Plugin.SSE = config.SSEEvents
				}
			}))
			rt, err := NewChecked(cfg)
			if err != nil {
				t.Fatal(err)
			}
			rl := rt.Load().listeners["edge"]
			if rl.PluginV4 == nil || rl.Pipeline.Mode != tc.pipeline || rl.PluginV4.Plan() != tc.plan {
				t.Fatalf("resolved mode=%v plan=%b, want mode=%v plan=%b", rl.Pipeline.Mode, rl.PluginV4.Plan(), tc.pipeline, tc.plan)
			}
		})
	}
}

// TestResolveOverlapPipeline covers the registry-side mapping and fail-fast
// rules for overlap_bytes, including a programmatic config without Validate.
func TestResolveOverlapPipeline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*config.PluginConfig)
		want     int
		required bool
		wantErr  bool
	}{
		{name: "disabled", mutate: func(pc *config.PluginConfig) { pc.BodyPolicy = config.BodyPolicyBoth }},
		{name: "enabled", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.OverlapBytes = 64
		}, want: 64, required: true},
		{name: "no body", mutate: func(pc *config.PluginConfig) { pc.OverlapBytes = 8 }, wantErr: true},
		{name: "negative", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.OverlapBytes = -1
		}, wantErr: true},
		{name: "above maximum", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.OverlapBytes = abi4.MaxOverlap + 1
		}, wantErr: true},
		{name: "buffered", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.BodyMode = config.BodyModeBuffered
			pc.OverlapBytes = 8
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			tc.mutate(&pc)
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if pipeline.Overlap != tc.want {
				t.Fatalf("pipeline overlap = %d, want %d", pipeline.Overlap, tc.want)
			}
			if got := opts.RequiredCaps&abi4.CapOverlap != 0; got != tc.required {
				t.Fatalf("required CapOverlap = %v, want %v (caps %#x)", got, tc.required, opts.RequiredCaps)
			}
		})
	}
}

// TestResolveHoldbackPipeline covers the registry-side mapping and fail-fast
// rules for holdback_bytes, including a programmatic config without Validate.
// Holdback reuses the CapSpans or CapOverlap requirement of its mechanism and
// adds no capability of its own.
func TestResolveHoldbackPipeline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*config.PluginConfig)
		want    int
		spans   bool
		overlap bool
		wantErr bool
	}{
		{name: "redact", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.HoldbackBytes = 32
		}, want: 32, spans: true},
		{name: "overlap", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.OverlapBytes = 16
			pc.HoldbackBytes = 8
		}, want: 8, overlap: true},
		{name: "disabled", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.MutationPolicy = config.MutationPolicyRedact
		}, spans: true},
		{name: "no body", mutate: func(pc *config.PluginConfig) {
			pc.HeadPolicy = config.HeadPolicyEach
			pc.HoldbackBytes = 4
		}, wantErr: true},
		{name: "head first", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.HoldbackBytes = 4
		}, wantErr: true},
		{name: "buffered", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.BodyMode = config.BodyModeBuffered
			pc.HoldbackBytes = 4
		}, wantErr: true},
		{name: "chunked", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.Chunked = config.ChunkedDecode
			pc.HoldbackBytes = 4
		}, wantErr: true},
		{name: "sse events", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyRequest
			pc.HeadPolicy = config.HeadPolicyEach
			pc.OverlapBytes = 16
			pc.SSE = config.SSEEvents
			pc.HoldbackBytes = 4
		}, wantErr: true},
		{name: "no mechanism", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.HoldbackBytes = 4
		}, wantErr: true},
		{name: "negative", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.HoldbackBytes = -1
		}, wantErr: true},
		{name: "above maximum", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeadPolicy = config.HeadPolicyEach
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.HoldbackBytes = abi4.MaxHoldback + 1
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			tc.mutate(&pc)
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if pipeline.Holdback != tc.want {
				t.Fatalf("pipeline holdback = %d, want %d", pipeline.Holdback, tc.want)
			}
			if opts.AllowSpans != tc.spans {
				t.Fatalf("AllowSpans = %v, want %v", opts.AllowSpans, tc.spans)
			}
			if got := opts.RequiredCaps.Has(abi4.CapSpans); got != tc.spans {
				t.Fatalf("required CapSpans = %v, want %v (caps %#x)", got, tc.spans, opts.RequiredCaps)
			}
			if got := opts.RequiredCaps.Has(abi4.CapOverlap); got != tc.overlap {
				t.Fatalf("required CapOverlap = %v, want %v (caps %#x)", got, tc.overlap, opts.RequiredCaps)
			}
		})
	}
}

// TestResolveBufferedPipeline covers the registry-side fail-fast rules for
// body_mode buffered, including the default limit and window derivation.
func TestResolveBufferedPipeline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*config.PluginConfig)
		wantErr bool
	}{
		{name: "default", mutate: func(pc *config.PluginConfig) {
			pc.BodyMode = config.BodyModeBuffered
			pc.BodyPolicy = config.BodyPolicyBoth
		}},
		{name: "explicit", mutate: func(pc *config.PluginConfig) {
			pc.BodyMode = config.BodyModeBuffered
			pc.BodyPolicy = config.BodyPolicyRequest
			pc.MaxBufferedBody = 4096
		}, wantErr: false},
		{name: "no body", mutate: func(pc *config.PluginConfig) {
			pc.BodyMode = config.BodyModeBuffered
		}, wantErr: true},
		{name: "mutation", mutate: func(pc *config.PluginConfig) {
			pc.BodyMode = config.BodyModeBuffered
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.MutationPolicy = config.MutationPolicyReplace
		}, wantErr: true},
		{name: "unknown", mutate: func(pc *config.PluginConfig) {
			pc.BodyMode = "whole"
			pc.BodyPolicy = config.BodyPolicyBoth
		}, wantErr: true},
		{name: "max framed", mutate: func(pc *config.PluginConfig) { pc.MaxBufferedBody = 4096 }, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			tc.mutate(&pc)
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			wantMax := pc.MaxBufferedBody
			if wantMax == 0 {
				wantMax = config.DefaultMaxBufferedBody
			}
			if !pipeline.Buffered || pipeline.MaxBufferedBody != wantMax {
				t.Fatalf("pipeline = %+v, want buffered max=%d", pipeline, wantMax)
			}
			if opts.InCap == 0 || opts.OutCap == 0 || opts.Plan&abi4.InspectBodyReplace == 0 {
				t.Fatalf("options = %+v, want buffered windows and plan bit", opts)
			}
		})
	}
}

// TestResolveRedactPipeline covers the registry-side mapping and fail-fast
// rules for mutation_policy redact, including a programmatic config without
// Validate. Redaction is span-based: it never sets the replacement plan bit
// and never requires CapBodyReplace.
func TestResolveRedactPipeline(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(*config.PluginConfig)
		spans      bool
		buffered   bool
		replaceBit bool
		wantErr    bool
	}{
		{name: "framed", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.MutationPolicy = config.MutationPolicyRedact
		}, spans: true},
		{name: "buffered", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.BodyMode = config.BodyModeBuffered
			pc.MutationPolicy = config.MutationPolicyRedact
		}, spans: true, buffered: true},
		{name: "none buffered", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.BodyMode = config.BodyModeBuffered
		}, buffered: true, replaceBit: true},
		{name: "no body", mutate: func(pc *config.PluginConfig) {
			pc.MutationPolicy = config.MutationPolicyRedact
		}, wantErr: true},
		{name: "sse events", mutate: func(pc *config.PluginConfig) {
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.MutationPolicy = config.MutationPolicyRedact
			pc.SSE = config.SSEEvents
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			tc.mutate(&pc)
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if opts.AllowSpans != tc.spans {
				t.Fatalf("AllowSpans = %v, want %v", opts.AllowSpans, tc.spans)
			}
			if got := opts.RequiredCaps.Has(abi4.CapSpans); got != tc.spans {
				t.Fatalf("required CapSpans = %v, want %v (caps %#x)", got, tc.spans, opts.RequiredCaps)
			}
			if pipeline.ReplaceBody {
				t.Fatalf("pipeline = %+v: redact and none must not replace the body", pipeline)
			}
			if got := opts.Plan&abi4.InspectBodyReplace != 0; got != tc.replaceBit {
				t.Fatalf("plan bit InspectBodyReplace = %v, want %v (plan %b)", got, tc.replaceBit, opts.Plan)
			}
			// The engine requires Plan.RequiredCaps() plus the explicit caps;
			// CapBodyReplace is implied by the plan bit, so this is the
			// effective requirement at load.
			effective := opts.Plan.RequiredCaps() | opts.RequiredCaps
			if got := effective.Has(abi4.CapBodyReplace); got != tc.replaceBit {
				t.Fatalf("effective CapBodyReplace requirement = %v, want %v (caps %#x)", got, tc.replaceBit, effective)
			}
			if pipeline.Buffered != tc.buffered {
				t.Fatalf("pipeline = %+v, want buffered=%v", pipeline, tc.buffered)
			}
			if tc.buffered && (opts.InCap == 0 || opts.OutCap == 0) {
				t.Fatalf("options = %+v, want buffered windows", opts)
			}
		})
	}
}

// TestResolveHeaderOpsPipeline covers the registry-side mapping and fail-fast
// rules for header_ops, including a programmatic config without Validate.
func TestResolveHeaderOpsPipeline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*config.PluginConfig)
		want    bool
		wantErr bool
	}{
		{name: "disabled", mutate: func(_ *config.PluginConfig) {}},
		{name: "enabled", mutate: func(pc *config.PluginConfig) {
			pc.HeadPolicy = config.HeadPolicyEach
			pc.HeaderOps = true
		}, want: true},
		{name: "with body", mutate: func(pc *config.PluginConfig) {
			pc.HeadPolicy = config.HeadPolicyEach
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.HeaderOps = true
		}, want: true},
		{name: "head first", mutate: func(pc *config.PluginConfig) { pc.HeaderOps = true }, wantErr: true},
		{name: "head empty", mutate: func(pc *config.PluginConfig) {
			pc.HeaderOps = true
		}, wantErr: true},
		{name: "headers mode", mutate: func(pc *config.PluginConfig) {
			pc.DataMode = config.DataModeHeaders
			pc.HeaderOps = true
		}, wantErr: true},
		{name: "once mode", mutate: func(pc *config.PluginConfig) {
			pc.DataMode = config.DataModeOnce
			pc.HeaderOps = true
		}, wantErr: true},
		{name: "stream mode", mutate: func(pc *config.PluginConfig) {
			pc.DataMode = config.DataModeStream
			pc.HeaderOps = true
		}, wantErr: true},
		{name: "lifecycle mode", mutate: func(pc *config.PluginConfig) {
			pc.DataMode = ""
			pc.HeaderOps = true
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			tc.mutate(&pc)
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if pipeline.HeaderOps != tc.want {
				t.Fatalf("pipeline header ops = %v, want %v", pipeline.HeaderOps, tc.want)
			}
			if opts.AllowHeaderOps != tc.want {
				t.Fatalf("AllowHeaderOps = %v, want %v", opts.AllowHeaderOps, tc.want)
			}
			if got := opts.RequiredCaps.Has(abi4.CapHeaderOps); got != tc.want {
				t.Fatalf("required CapHeaderOps = %v, want %v (caps %#x)", got, tc.want, opts.RequiredCaps)
			}
		})
	}
}

// TestSamePluginConfigHeaderOps pins that a changed header_ops key forces a new
// cached engine instead of reusing one built with a different policy.
func TestSamePluginConfigHeaderOps(t *testing.T) {
	base := config.PluginConfig{
		Path:       "plugin.wasm",
		DataMode:   config.DataModeHTTP,
		HeadPolicy: config.HeadPolicyEach,
		Timeout:    time.Second,
	}
	other := base
	other.HeaderOps = true
	if samePluginConfig(base, other) {
		t.Fatal("header_ops change was treated as the same plugin configuration")
	}
	if !samePluginConfig(base, base) {
		t.Fatal("identical plugin configurations were treated as different")
	}
}

// TestResolveChunkedAndSSE covers the registry-side mapping and fail-fast rules
// for the chunked and sse keys, including a programmatic config without
// Validate.
func TestResolveChunkedAndSSE(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*config.PluginConfig)
		chunked bool
		sse     bool
		plan    abi4.Plan
		wantErr bool
	}{
		{name: "chunked", mutate: func(pc *config.PluginConfig) { pc.Chunked = config.ChunkedDecode },
			chunked: true, plan: abi4.InspectRequestHeaders},
		{name: "sse", mutate: func(pc *config.PluginConfig) { pc.SSE = config.SSEEvents },
			sse: true, plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectSSEEvents},
		{name: "sse response body", mutate: func(pc *config.PluginConfig) {
			pc.SSE = config.SSEEvents
			pc.BodyPolicy = config.BodyPolicyResponse
		}, sse: true, plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectSSEEvents},
		{name: "sse both bodies", mutate: func(pc *config.PluginConfig) {
			pc.SSE = config.SSEEvents
			pc.BodyPolicy = config.BodyPolicyBoth
		}, sse: true, plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectSSEEvents},
		{name: "chunked and sse", mutate: func(pc *config.PluginConfig) {
			pc.Chunked = config.ChunkedDecode
			pc.SSE = config.SSEEvents
		}, chunked: true, sse: true, plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectSSEEvents},
		{name: "sse buffered", mutate: func(pc *config.PluginConfig) {
			pc.SSE = config.SSEEvents
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.BodyMode = config.BodyModeBuffered
		}, wantErr: true},
		{name: "sse replace", mutate: func(pc *config.PluginConfig) {
			pc.SSE = config.SSEEvents
			pc.BodyPolicy = config.BodyPolicyBoth
			pc.MutationPolicy = config.MutationPolicyReplace
		}, wantErr: true},
		{name: "chunked on headers", mutate: func(pc *config.PluginConfig) {
			pc.DataMode = config.DataModeHeaders
			pc.Chunked = config.ChunkedDecode
		}, wantErr: true},
		{name: "sse on once", mutate: func(pc *config.PluginConfig) {
			pc.DataMode = config.DataModeOnce
			pc.SSE = config.SSEEvents
		}, wantErr: true},
		{name: "unknown chunked", mutate: func(pc *config.PluginConfig) { pc.Chunked = "accept" }, wantErr: true},
		{name: "unknown sse", mutate: func(pc *config.PluginConfig) { pc.SSE = "stream" }, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := config.PluginConfig{Wasm: []byte{0}, DataMode: config.DataModeHTTP, Timeout: time.Second}
			tc.mutate(&pc)
			pipeline, opts, err := resolvePluginPlan(pc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolve accepted %+v (pipeline %+v)", pc, pipeline)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if pipeline.Chunked != tc.chunked || pipeline.SSE != tc.sse {
				t.Fatalf("pipeline = %+v, want chunked=%v sse=%v", pipeline, tc.chunked, tc.sse)
			}
			if opts.Plan != tc.plan {
				t.Fatalf("plan = %b, want %b", opts.Plan, tc.plan)
			}
			if tc.sse && opts.RequiredCaps&abi4.CapSSEEvents == 0 {
				t.Fatalf("options do not require CapSSEEvents: %#x", opts.RequiredCaps)
			}
		})
	}
}

var (
	sinkSnapshot *Snapshot
	sinkVersion  uint64
)

func edgeConfig(backends []string, mutate func(*config.ListenerConfig)) *config.Config {
	lc := config.ListenerConfig{
		Name: "edge", Addr: "127.0.0.1:0", UpstreamPool: "web", DialTimeout: time.Second,
	}
	if mutate != nil {
		mutate(&lc)
	}
	return &config.Config{
		Version: 1, Listeners: []config.ListenerConfig{lc},
		Pools: map[string]config.PoolConfig{"web": {Servers: backends}},
	}
}

func validated(tb testing.TB, cfg *config.Config) *config.Config {
	tb.Helper()
	if err := configtest.Apply(cfg).Validate(); err != nil {
		tb.Fatalf("validate: %v", err)
	}
	return cfg
}

func startEcho(tb testing.TB) string {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen echo: %v", err)
	}
	tb.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						if _, werr := c.Write(buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func wasmOnHeadersDenyX() []byte {
	return []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x0c, 0x02,
		0x60, 0x03, 0x7e, 0x7f, 0x7f, 0x01, 0x7f,
		0x60, 0x00, 0x01, 0x7f,
		0x03, 0x03, 0x02, 0x00, 0x01,
		0x05, 0x03, 0x01, 0x00, 0x01,
		0x07, 0x25, 0x03,
		0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00,
		0x0a, 'o', 'n', '_', 'h', 'e', 'a', 'd', 'e', 'r', 's', 0x00, 0x00,
		0x0b, 'o', 'n', '_', 'd', 'a', 't', 'a', '_', 'p', 't', 'r', 0x00, 0x01,
		0x0a, 0x14, 0x02,
		0x0b, 0x00, 0x20, 0x01, 0x2d, 0x00, 0x00, 0x41, 0xd8, 0x00, 0x46, 0x0b,
		0x06, 0x00, 0x41, 0x80, 0x80, 0x02, 0x0b,
	}
}

func v4ULEB(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if n == 0 {
			return out
		}
	}
}

func v4SLEB(n int32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if (n == 0 && b&0x40 == 0) || (n == -1 && b&0x40 != 0) {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func v4Section(id byte, payload []byte) []byte {
	out := []byte{id}
	out = append(out, v4ULEB(uint32(len(payload)))...)
	return append(out, payload...)
}

func v4Entry(body []byte) []byte {
	out := v4ULEB(uint32(len(body)))
	return append(out, body...)
}

// v4Module builds a minimal ABI v4 module exporting memory, on_event, wg_abi,
// wg_caps, wg_buf_ptr and wg_buf_len. on_event returns the supplied i64 and the
// module declares all L7 capabilities (header + opaque).
func v4Module(onEvent []byte) []byte {
	return v4ModuleCaps(onEvent, 0x47)
}

const v4FixtureOutPtr = 50000

func v4ModuleCaps(onEvent []byte, caps uint64) []byte {
	return v4ModuleWindow(onEvent, caps, 4096, 49152, v4FixtureOutPtr, 4096, 1)
}

// v4BufferedModule exports windows large enough for the buffered test body: a
// 48 KiB IN window and a 32 KiB OUT window in two memory pages.
func v4BufferedModule(onEvent []byte, caps uint64) []byte {
	return v4ModuleWindow(onEvent, caps, 4096, 49152, 65536, 32768, 2)
}

func v4ModuleWindow(onEvent []byte, caps uint64, inPtr, inLen, outPtr, outLen uint32, pages byte) []byte {
	types := []byte{
		0x03,
		0x60, 0x05, 0x7e, 0x7f, 0x7f, 0x7f, 0x7f, 0x01, 0x7e,
		0x60, 0x00, 0x01, 0x7f,
		0x60, 0x00, 0x01, 0x7e,
	}
	funcs := []byte{0x07, 0x00, 0x01, 0x02, 0x01, 0x01, 0x01, 0x01}
	memory := []byte{0x01, 0x00, pages}

	exports := []byte{0x08}
	addExport := func(name string, idx uint32) {
		exports = append(exports, v4ULEB(uint32(len(name)))...)
		exports = append(exports, name...)
		exports = append(exports, 0x00)
		exports = append(exports, v4ULEB(idx)...)
	}
	exports = append(exports, 6, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00)
	addExport("on_event", 0)
	addExport("wg_abi", 1)
	addExport("wg_caps", 2)
	addExport("wg_buf_ptr", 3)
	addExport("wg_buf_len", 4)
	addExport("wg_out_ptr", 5)
	addExport("wg_out_len", 6)

	intConst := func(op byte, v uint32) []byte {
		body := []byte{0x00, op}
		body = append(body, v4ULEB(v)...)
		return append(body, 0x0b)
	}
	i64Const := func(v uint64) []byte {
		body := []byte{0x00, 0x42}
		body = append(body, v4SLEB(int32(v))...)
		return append(body, 0x0b)
	}

	code := make([]byte, 1, len(onEvent)+64)
	code[0] = 7
	code = append(code, v4Entry(onEvent)...)
	code = append(code, v4Entry(intConst(0x41, 0x0400))...)
	code = append(code, v4Entry(i64Const(caps))...)
	code = append(code, v4Entry(intConst(0x41, inPtr))...)
	code = append(code, v4Entry(intConst(0x41, inLen))...)
	code = append(code, v4Entry(intConst(0x41, outPtr))...)
	code = append(code, v4Entry(intConst(0x41, outLen))...)
	out := make([]byte, 0, len(code)+len(exports)+64)
	out = append(out, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	out = append(out, v4Section(0x01, types)...)
	out = append(out, v4Section(0x03, funcs)...)
	out = append(out, v4Section(0x05, memory)...)
	out = append(out, v4Section(0x07, exports)...)
	out = append(out, v4Section(0x0a, code)...)
	return out
}

// v4Verdict returns a v4 module whose on_event returns verdict.
func v4Verdict(verdict byte) []byte {
	return v4Module([]byte{0x00, 0x42, verdict, 0x0b})
}

func v4Lifecycle(accept byte) []byte {
	types := []byte{0x04, 0x60, 0x03, 0x7e, 0x7e, 0x7f, 0x01, 0x7f, 0x60, 0x00, 0x01, 0x7f, 0x60, 0x00, 0x01, 0x7e, 0x60, 0x04, 0x7e, 0x7e, 0x7e, 0x7e, 0x00}
	funcs := []byte{0x04, 0x00, 0x01, 0x02, 0x03}
	exports := []byte{0x04}
	add := func(name string, idx uint32) {
		exports = append(exports, v4ULEB(uint32(len(name)))...)
		exports = append(exports, name...)
		exports = append(exports, 0x00)
		exports = append(exports, v4ULEB(idx)...)
	}
	add("on_accept", 0)
	add("wg_abi", 1)
	add("wg_caps", 2)
	add("on_close", 3)
	code := make([]byte, 1, 32)
	code[0] = 0x04
	code = append(code, v4Entry([]byte{0x00, 0x41, accept, 0x0b})...)
	code = append(code, v4Entry([]byte{0x00, 0x41, 0x80, 0x08, 0x0b})...)
	caps := append([]byte{0x00, 0x42}, v4SLEB(0x100)...)
	code = append(code, v4Entry(append(caps, 0x0b))...)
	code = append(code, v4Entry([]byte{0x00, 0x0b})...)
	out := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	out = append(out, v4Section(0x01, types)...)
	out = append(out, v4Section(0x03, funcs)...)
	out = append(out, v4Section(0x07, exports)...)
	return append(out, v4Section(0x0a, code)...)
}
