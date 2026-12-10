// Package plugindev runs one compiled ABI v4 guest against one fixture with the
// production engine. It is the shared implementation behind "wasmgate plugin
// run" and "wasmgate plugin test"; it is not a second interpreter.
//
// A run is deterministic: the package reads no clock other than the engine's own
// call measurement, opens no sockets, and uses no randomness. The only
// non-deterministic value in Result is Elapsed.
package plugindev

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/redact"
)

// Fixture phases accepted in Fixture.Phase.
const (
	PhaseLifecycle       = "lifecycle"
	PhaseRequestHeaders  = "request_headers"
	PhaseRequestBody     = "request_body"
	PhaseResponseHeaders = "response_headers"
	PhaseResponseBody    = "response_body"
	PhaseOpaque          = "opaque"
	PhaseSSEEvent        = "sse_event"
)

const (
	connFlagSNI      uint32 = 1 << 0
	connFlagALPN     uint32 = 1 << 1
	connFlagUpstream uint32 = 1 << 3
)

// Limits bounds one local run. Every engine limit has a safe default; the zero
// value selects DefaultLimits. A negative field is rejected before the module
// is loaded.
type Limits struct {
	// Timeout bounds one guest call. Zero selects the engine default (1s).
	Timeout time.Duration
	// InCap is the IN window size in bytes. Zero selects the engine default
	// (40 KiB).
	InCap int
	// OutCap is the OUT window size in bytes. Zero selects the engine default
	// (4 KiB).
	OutCap int
	// MaxMemoryPages caps linear memory per instance. Zero selects the engine
	// default (17 pages).
	MaxMemoryPages uint32
	// MaxInstances bounds concurrent instances. Zero selects one, which is
	// enough for a single local run and the smallest safe value.
	MaxInstances int
	// HeaderIndexCap bounds the header index built for header phases. Zero
	// selects the engine default (512).
	HeaderIndexCap int
}

// DefaultLimits returns the limits used by Run. The values mirror the engine's
// defaults except for MaxInstances, which is one because a fixture run is
// sequential.
func DefaultLimits() Limits {
	return Limits{
		Timeout:        abi4.DefaultHookTimeout,
		InCap:          abi4.DefaultInCap,
		OutCap:         abi4.DefaultOutCap,
		MaxMemoryPages: abi4.DefaultMaxMemoryPages,
		MaxInstances:   1,
		HeaderIndexCap: abi4.DefaultHeaderIndexCap,
	}
}

// withDefaults fills zero fields from DefaultLimits and rejects negative ones.
func (l Limits) withDefaults() (Limits, error) {
	def := DefaultLimits()
	if l.Timeout < 0 || l.InCap < 0 || l.OutCap < 0 || l.MaxInstances < 0 || l.HeaderIndexCap < 0 {
		return Limits{}, errors.New("plugindev: limits must not be negative")
	}
	if l.Timeout == 0 {
		l.Timeout = def.Timeout
	}
	if l.InCap == 0 {
		l.InCap = def.InCap
	}
	if l.OutCap == 0 {
		l.OutCap = def.OutCap
	}
	if l.MaxMemoryPages == 0 {
		l.MaxMemoryPages = def.MaxMemoryPages
	}
	if l.MaxInstances == 0 {
		l.MaxInstances = def.MaxInstances
	}
	if l.HeaderIndexCap == 0 {
		l.HeaderIndexCap = def.HeaderIndexCap
	}
	return l, nil
}

// Fixture is one JSON-described guest call. Only Phase is required.
type Fixture struct {
	// Name identifies the fixture in reports. It defaults to the file name in
	// "plugin test".
	Name string `json:"name,omitempty"`
	// Phase is one of lifecycle, request_headers, request_body,
	// response_headers, response_body, sse_event or opaque.
	Phase string `json:"phase"`
	// Flags lists event flags: first, last, truncated, client_to_server and
	// server_to_client. Omitted flags select a phase default; an explicit empty
	// list selects no flags.
	Flags []string `json:"flags,omitempty"`
	// Block is the event payload, base64 in JSON. For header phases it is a
	// complete CRLF-terminated HTTP head unless Headers is set.
	Block []byte `json:"block,omitempty"`
	// Overlap is the already-seen body prefix, base64 in JSON. It is valid
	// only for request_body and response_body phases and requires the guest to
	// declare CapOverlap. The runner presents it through IN section 7.
	Overlap []byte `json:"overlap,omitempty"`
	// Headers builds a header block from "Name: value" lines. When set, Block
	// must be empty or contain only the CRLF-terminated start line; the runner
	// appends the lines and the terminating blank line before indexing. It is
	// valid only for request_headers and response_headers.
	Headers []string `json:"headers,omitempty"`
	// State is the IN state section, base64 in JSON. A present empty value is
	// distinct from an omitted one and requires CapStateIn from the guest.
	State *[]byte `json:"state,omitempty"`
	// Conn is optional connection metadata for pre-dial events and the source
	// address for lifecycle hooks.
	Conn *Conn `json:"conn,omitempty"`
	// Counters is optional rate-limiter metadata for pre-dial events. The
	// engine drops it when the guest does not declare CapRateCounters.
	Counters *Counters `json:"counters,omitempty"`
	// RoutePools is the host-side route table size used to validate route
	// verdicts. It is zero unless the fixture exercises routing.
	RoutePools int `json:"route_pools,omitempty"`
	// BodyReplace adds whole-body replacement to the engine plan, so a guest
	// declaring CapBodyReplace may return OUT section 11. It is valid only for
	// request_body and response_body phases.
	BodyReplace bool `json:"body_replace,omitempty"`
	// Spans enables OUT section 9, so a guest declaring CapSpans may name
	// fresh body ranges to mask. It adds CapSpans to the required caps and
	// AllowSpans to the engine policy. It is valid only for request_body and
	// response_body phases, and it is mutually exclusive with BodyReplace.
	Spans bool `json:"spans,omitempty"`
	// HeaderOps enables OUT section 10, so a guest declaring CapHeaderOps may
	// return mask and drop operations for the header index of a head. It adds
	// CapHeaderOps to the required caps and AllowHeaderOps to the engine
	// policy. It is valid only for request_headers and response_headers, and
	// it is mutually exclusive with BodyReplace and Spans. Overlap is
	// body-only, so a header-ops run never carries it.
	HeaderOps bool `json:"header_ops,omitempty"`
	// Expect, when set, turns the run into a test: a difference is reported as
	// an error that names every mismatched field.
	Expect *Expect `json:"expect,omitempty"`
}

// Conn describes optional connection metadata. IP strings are parsed with
// net.ParseIP; IPv4 addresses are stored IPv4-mapped, matching the lifecycle
// hook encoding. Ports must be in 0..65535.
type Conn struct {
	RemoteIP     string `json:"remote_ip,omitempty"`
	RemotePort   int    `json:"remote_port,omitempty"`
	LocalIP      string `json:"local_ip,omitempty"`
	LocalPort    int    `json:"local_port,omitempty"`
	UpstreamIP   string `json:"upstream_ip,omitempty"`
	UpstreamPort int    `json:"upstream_port,omitempty"`
	SNI          string `json:"sni,omitempty"`
	ALPN         string `json:"alpn,omitempty"`
	// Flags adds explicit ABI v4 ConnInfo flag bits, for example the
	// tls_terminated bit. Bits for SNI, ALPN and upstream are derived from the
	// fields above.
	Flags uint32 `json:"flags,omitempty"`
}

// Counters mirrors the ABI v4 section 8 rate-limiter snapshot.
type Counters struct {
	IPWindow         uint32 `json:"ip_window,omitempty"`
	SubnetWindow     uint32 `json:"subnet_window,omitempty"`
	IPConcurrent     uint32 `json:"ip_concurrent,omitempty"`
	SubnetConcurrent uint32 `json:"subnet_concurrent,omitempty"`
	BanStrikes       uint32 `json:"ban_strikes,omitempty"`
	WindowMillis     uint32 `json:"window_millis,omitempty"`
}

// Expect is the optional expected result. Absent fields are not compared.
type Expect struct {
	Verdict     *ExpectVerdict `json:"verdict,omitempty"`
	Mutation    *[]byte        `json:"mutation,omitempty"`
	BodyReplace *[]byte        `json:"body_replace,omitempty"`
	State       *[]byte        `json:"state,omitempty"`
	// Spans, when set, must match Result.Spans in exact order.
	Spans *[]Span `json:"spans,omitempty"`
	// HeaderOps, when set, must match Result.HeaderOps in exact order.
	HeaderOps *[]HeaderOp `json:"header_ops,omitempty"`
}

// ExpectVerdict is an expected verdict. JSON accepts "allow", "deny", a
// non-negative route index number, or a numeric string.
type ExpectVerdict struct {
	// Value is the parsed verdict compared with Result.Verdict.
	Value abi4.Verdict
}

// UnmarshalJSON implements json.Unmarshaler. It rejects negative verdicts and
// unknown names before any module is loaded.
func (v *ExpectVerdict) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var name string
		if err := json.Unmarshal(data, &name); err != nil {
			return err
		}
		switch strings.ToLower(name) {
		case "allow":
			v.Value = abi4.VerdictAllow
		case "deny":
			v.Value = abi4.VerdictDeny
		default:
			n, err := strconv.ParseInt(name, 10, 32)
			if err != nil || n < 0 {
				return fmt.Errorf("verdict must be \"allow\", \"deny\" or a non-negative route index, got %q", name)
			}
			v.Value = abi4.Verdict(n)
		}
		return nil
	}
	var n int32
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("verdict must be \"allow\", \"deny\" or a non-negative route index: %w", err)
	}
	if n < 0 {
		return fmt.Errorf("verdict must be non-negative, got %d", n)
	}
	v.Value = abi4.Verdict(n)
	return nil
}

// Span describes one body span record. Start and End are byte offsets in the
// fresh payload the guest processed, with End exclusive. Spans are available
// only when Fixture.Spans enables them.
type Span struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// HeaderOp describes one header index operation from OUT section 10. Op is
// "mask" to overwrite the bytes of one header value or "drop" to remove one
// complete header line. Index addresses the entry of the header index built
// from the head that the operation applies to.
type HeaderOp struct {
	Op    string `json:"op"`
	Index int    `json:"index"`
}

// Result is one validated guest call. Mutation, BodyReplace and State are nil
// when the guest omitted them and point to an empty slice when it emitted an
// explicitly empty section. Spans and HeaderOps are nil when the guest omitted
// their section or returned no records. Elapsed is the guest execution time and
// the only non-deterministic field.
type Result struct {
	Verdict     abi4.Verdict `json:"verdict"`
	Mutation    *[]byte      `json:"mutation,omitempty"`
	BodyReplace *[]byte      `json:"body_replace,omitempty"`
	State       *[]byte      `json:"state,omitempty"`
	// Spans lists OUT section 9 records as fresh-payload byte ranges in guest
	// order. It stays empty unless Fixture.Spans enables spans.
	Spans []Span `json:"spans,omitempty"`
	// HeaderOps lists OUT section 10 records as mask and drop operations on the
	// head's header index, in guest order. It stays empty unless
	// Fixture.HeaderOps enables header ops.
	HeaderOps []HeaderOp    `json:"header_ops,omitempty"`
	Elapsed   time.Duration `json:"elapsed"`
	Discarded bool          `json:"discarded"`
}

// Run executes fixture against the module at wasmPath with DefaultLimits.
func Run(ctx context.Context, wasmPath string, fixture Fixture) (Result, error) {
	return RunWithLimits(ctx, wasmPath, fixture, Limits{})
}

// RunWithLimits executes fixture against the production engine. The engine
// compiles the module and validates its declared exports and capability bits;
// neither the plan nor the caps are read from a configuration or from the
// fixture. The fixture phase selects the smallest plan that can load and
// dispatch it, and the engine refuses the module when the declared caps do not
// cover that plan.
//
// It returns a Result with the verdict and effects even when the guest denies.
// An error means the module failed to load, the fixture was invalid, the guest
// trapped, or Expect did not match; in the last case the error lists every
// mismatched field.
func RunWithLimits(ctx context.Context, wasmPath string, fixture Fixture, limits Limits) (Result, error) {
	limits, err := limits.withDefaults()
	if err != nil {
		return Result{}, err
	}
	phase, plan, err := planForPhase(fixture.Phase)
	if err != nil {
		return Result{}, err
	}
	requiredCaps := abi4.Caps(0)
	if fixture.HeaderOps {
		if phase != abi4.PhaseRequestHeaders && phase != abi4.PhaseResponseHeaders {
			return Result{}, errors.New("plugindev: header_ops requires request_headers or response_headers")
		}
		if fixture.BodyReplace {
			return Result{}, errors.New("plugindev: header_ops and body_replace are mutually exclusive")
		}
		if fixture.Spans {
			return Result{}, errors.New("plugindev: header_ops and spans are mutually exclusive")
		}
		requiredCaps |= abi4.CapHeaderOps
	}
	if fixture.BodyReplace {
		if plan&(abi4.InspectRequestBody|abi4.InspectResponseBody) == 0 {
			return Result{}, errors.New("plugindev: body_replace requires request_body or response_body")
		}
		plan |= abi4.InspectBodyReplace
	}
	if fixture.RoutePools < 0 {
		return Result{}, errors.New("plugindev: route_pools must not be negative")
	}
	if fixture.Spans {
		if plan&(abi4.InspectRequestBody|abi4.InspectResponseBody) == 0 {
			return Result{}, errors.New("plugindev: spans requires request_body or response_body")
		}
		if fixture.BodyReplace {
			return Result{}, errors.New("plugindev: spans and body_replace are mutually exclusive")
		}
		requiredCaps |= abi4.CapSpans
	}
	if len(fixture.Overlap) != 0 {
		if plan&(abi4.InspectRequestBody|abi4.InspectResponseBody) == 0 {
			return Result{}, errors.New("plugindev: overlap requires request_body or response_body")
		}
		if len(fixture.Overlap) > abi4.MaxOverlap {
			return Result{}, fmt.Errorf("plugindev: overlap is %d bytes, maximum is %d", len(fixture.Overlap), abi4.MaxOverlap)
		}
		requiredCaps |= abi4.CapOverlap
	}
	eng, err := abi4.LoadFile(ctx, wasmPath, abi4.Options{
		Plan:           plan,
		RequiredCaps:   requiredCaps,
		InCap:          limits.InCap,
		OutCap:         limits.OutCap,
		MaxMemoryPages: limits.MaxMemoryPages,
		Timeout:        limits.Timeout,
		RoutePools:     fixture.RoutePools,
		HeaderIndexCap: limits.HeaderIndexCap,
		MaxInstances:   limits.MaxInstances,
		AllowSpans:     fixture.Spans,
		AllowHeaderOps: fixture.HeaderOps,
	})
	if err != nil {
		return Result{}, fmt.Errorf("plugindev: load %s: %w", filepath.Base(wasmPath), err)
	}
	defer func() { _ = eng.Close(context.Background()) }()

	var res Result
	if phase == abi4.Phase(0) {
		res, err = runLifecycle(ctx, eng, fixture)
	} else {
		res, err = runEvent(ctx, eng, fixture, phase, limits)
	}
	res.Discarded = eng.Discarded() > 0
	if err != nil {
		return res, wrapFixture(fixture, err)
	}
	if err := fixture.check(res); err != nil {
		return res, err
	}
	return res, nil
}

// planForPhase maps a fixture phase to the engine plan. The plan is the input
// the engine needs before it can read wg_caps, so it is chosen from the phase
// the fixture asks to dispatch; the engine then validates the module's own
// declared capability bits against it. Body phases include their header phase
// because plan.Validate requires that pairing.
func planForPhase(name string) (abi4.Phase, abi4.Plan, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case PhaseLifecycle:
		return abi4.Phase(0), abi4.InspectLifecycle, nil
	case PhaseRequestHeaders:
		return abi4.PhaseRequestHeaders, abi4.InspectRequestHeaders, nil
	case PhaseRequestBody:
		return abi4.PhaseRequestBody, abi4.InspectRequestHeaders | abi4.InspectRequestBody, nil
	case PhaseResponseHeaders:
		return abi4.PhaseResponseHeaders, abi4.InspectResponseHeaders, nil
	case PhaseResponseBody:
		return abi4.PhaseResponseBody, abi4.InspectResponseHeaders | abi4.InspectResponseBody, nil
	case PhaseOpaque:
		return abi4.PhaseOpaqueStream, abi4.InspectOpaqueStream, nil
	case PhaseSSEEvent:
		return abi4.PhaseSSEEvent, abi4.InspectResponseHeaders | abi4.InspectSSEEvents, nil
	case "":
		return 0, 0, errors.New("plugindev: fixture phase is required")
	default:
		return 0, 0, fmt.Errorf("plugindev: unknown phase %q", name)
	}
}

func runLifecycle(ctx context.Context, eng *abi4.Engine, fx Fixture) (Result, error) {
	if len(fx.Flags) != 0 {
		return Result{}, errors.New("plugindev: lifecycle fixtures do not carry event flags")
	}
	if fx.Headers != nil || len(fx.Block) != 0 || fx.State != nil || fx.Counters != nil {
		return Result{}, errors.New("plugindev: lifecycle fixtures accept only conn metadata")
	}
	ip := net.IPv4(127, 0, 0, 1)
	port := 0
	if fx.Conn != nil {
		var err error
		ip, port, err = fx.Conn.endpoint()
		if err != nil {
			return Result{}, err
		}
	}
	verdict, elapsed, err := eng.OnAccept(ctx, ip, port)
	if err != nil {
		return Result{Verdict: verdict, Elapsed: elapsed}, err
	}
	return Result{Verdict: verdict, Elapsed: elapsed}, nil
}

func runEvent(ctx context.Context, eng *abi4.Engine, fx Fixture, phase abi4.Phase, limits Limits) (Result, error) {
	flags, err := parseFlags(fx.Flags, phase)
	if err != nil {
		return Result{}, err
	}
	block, err := eventBlock(fx, phase)
	if err != nil {
		return Result{}, err
	}
	ev := abi4.Event{Block: block, Overlap: fx.Overlap}
	if fx.State != nil {
		ev.State = *fx.State
	}
	if fx.Counters != nil {
		ev.Counters = fx.Counters.envelope()
	}
	// Match production: pre-dial metadata is only assembled for guests that
	// declare CapConnInfo. Appending the SNI/ALPN payload for a guest without
	// the cap would expose it as part of the blob.
	if fx.Conn != nil && eng.Caps().Has(abi4.CapConnInfo) {
		info, payload, err := fx.Conn.info(len(block))
		if err != nil {
			return Result{}, err
		}
		ev.Conn = info
		if len(payload) != 0 {
			ev.Block = append(append([]byte(nil), block...), payload...)
		}
	}
	if phase == abi4.PhaseRequestHeaders || phase == abi4.PhaseResponseHeaders {
		idx := make([]abi4.Ent, limits.HeaderIndexCap)
		var n int
		var start abi4.StartLine
		if phase == abi4.PhaseRequestHeaders {
			n, start, err = abi4.SplitHeaders(block, idx)
		} else {
			n, start, err = abi4.SplitResponseHeaders(block, idx)
		}
		if err != nil {
			return Result{}, fmt.Errorf("plugindev: header block: %w", err)
		}
		ev.Index = idx[:n]
		ev.Start = &start
	}
	result, err := eng.OnEventResult(ctx, 1, phase, flags, ev)
	res := Result{Verdict: result.Verdict, Elapsed: result.Elapsed}
	if result.MutationPresent {
		mutation := make([]byte, len(result.Mutation))
		copy(mutation, result.Mutation)
		res.Mutation = &mutation
	}
	if result.BodyReplacePresent {
		replace := make([]byte, len(result.BodyReplace))
		copy(replace, result.BodyReplace)
		res.BodyReplace = &replace
	}
	if result.StatePresent {
		state := make([]byte, len(result.State))
		copy(state, result.State)
		res.State = &state
	}
	if err != nil {
		return res, err
	}
	if result.SpansPresent {
		parsed, parseErr := redact.ParseSpans(result.Spans)
		if parseErr != nil {
			return res, fmt.Errorf("plugindev: spans: %w", parseErr)
		}
		if len(parsed) != 0 {
			spans := make([]Span, len(parsed))
			for i, sp := range parsed {
				spans[i] = Span{Start: int(sp.Off), End: int(sp.Off + sp.Len)}
			}
			res.Spans = spans
		}
	}
	if result.HeaderOpsPresent {
		parsed, parseErr := redact.ParseHeaderOps(result.HeaderOps)
		if parseErr != nil {
			return res, fmt.Errorf("plugindev: header ops: %w", parseErr)
		}
		if len(parsed) != 0 {
			ops := make([]HeaderOp, len(parsed))
			for i, op := range parsed {
				name, nameErr := headerOpName(op.Op)
				if nameErr != nil {
					return res, fmt.Errorf("plugindev: header ops: %w", nameErr)
				}
				ops[i] = HeaderOp{Op: name, Index: int(op.Index)}
			}
			res.HeaderOps = ops
		}
	}
	return res, nil
}

// headerOpName renders one decoded OUT section 10 operation. ParseHeaderOps
// accepts only OpMask and OpDrop, so any other code is an error rather than a
// silently rendered value.
func headerOpName(op redact.Op) (string, error) {
	switch op {
	case redact.OpMask:
		return "mask", nil
	case redact.OpDrop:
		return "drop", nil
	}
	return "", fmt.Errorf("unknown op %d", op)
}

// eventBlock returns the bytes the guest sees. For header phases a fixture may
// declare header lines separately; the start line stays in Block (or defaults
// to a minimal request/response line), so the host index is built from exactly
// the bytes the guest parses.
func eventBlock(fx Fixture, phase abi4.Phase) ([]byte, error) {
	headerPhase := phase == abi4.PhaseRequestHeaders || phase == abi4.PhaseResponseHeaders
	if len(fx.Headers) == 0 {
		return fx.Block, nil
	}
	if !headerPhase {
		return nil, fmt.Errorf("plugindev: headers is valid only for header phases, not %q", fx.Phase)
	}
	start := fx.Block
	if len(start) == 0 {
		if phase == abi4.PhaseRequestHeaders {
			start = []byte("GET / HTTP/1.1\r\n")
		} else {
			start = []byte("HTTP/1.1 200 OK\r\n")
		}
	}
	if !bytes.HasSuffix(start, []byte("\r\n")) || bytes.Count(start, []byte("\r\n")) != 1 {
		return nil, errors.New("plugindev: with headers set, block must be empty or a single CRLF-terminated start line")
	}
	var out bytes.Buffer
	out.Write(start)
	for _, line := range fx.Headers {
		if line == "" || strings.ContainsAny(line, "\r\n") || !strings.Contains(line, ":") {
			return nil, fmt.Errorf("plugindev: invalid header line %q", line)
		}
		out.WriteString(line)
		out.WriteString("\r\n")
	}
	out.WriteString("\r\n")
	return out.Bytes(), nil
}

func parseFlags(names []string, phase abi4.Phase) (abi4.Flags, error) {
	if names == nil {
		switch phase {
		case abi4.PhaseRequestHeaders, abi4.PhaseResponseHeaders:
			return abi4.FlagFirst | abi4.FlagLast, nil
		case abi4.PhaseRequestBody, abi4.PhaseResponseBody:
			return abi4.FlagFirst | abi4.FlagLast, nil
		case abi4.PhaseSSEEvent:
			return abi4.FlagFirst | abi4.FlagLast, nil
		case abi4.PhaseOpaqueStream:
			return abi4.FlagFirst | abi4.FlagClientToServer, nil
		}
		return 0, nil
	}
	var flags abi4.Flags
	for _, name := range names {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "first":
			flags |= abi4.FlagFirst
		case "last":
			flags |= abi4.FlagLast
		case "truncated":
			flags |= abi4.FlagTruncated
		case "client_to_server":
			flags |= abi4.FlagClientToServer
		case "server_to_client":
			flags |= abi4.FlagServerToClient
		default:
			return 0, fmt.Errorf("plugindev: unknown flag %q", name)
		}
	}
	return flags, nil
}

// endpoint returns the source address used by a lifecycle hook.
func (c *Conn) endpoint() (net.IP, int, error) {
	ip := net.IPv4(127, 0, 0, 1)
	if c.RemoteIP != "" {
		parsed := net.ParseIP(c.RemoteIP)
		if parsed == nil {
			return nil, 0, fmt.Errorf("plugindev: invalid remote_ip %q", c.RemoteIP)
		}
		ip = parsed
	}
	if c.RemotePort < 0 || c.RemotePort > 65535 {
		return nil, 0, fmt.Errorf("plugindev: remote_port %d is outside 0..65535", c.RemotePort)
	}
	return ip, c.RemotePort, nil
}

// info builds the ConnInfo section and the SNI/ALPN payload appended after the
// event block. Offsets are relative to base, which must be the block length
// before the payload is appended.
func (c *Conn) info(base int) (*abi4.ConnInfo, []byte, error) {
	var info abi4.ConnInfo
	var payload []byte
	var flags uint32

	remote, err := parseIP(c.RemoteIP)
	if err != nil {
		return nil, nil, err
	}
	local, err := parseIP(c.LocalIP)
	if err != nil {
		return nil, nil, err
	}
	upstream, err := parseIP(c.UpstreamIP)
	if err != nil {
		return nil, nil, err
	}
	if remote != nil {
		if remote.To4() != nil {
			info.Family = 4
		} else {
			info.Family = 6
		}
	}
	copyMappedIP(info.RemoteIP[:], remote)
	copyMappedIP(info.LocalIP[:], local)
	info.RemotePort, err = port(c.RemotePort)
	if err != nil {
		return nil, nil, err
	}
	info.LocalPort, err = port(c.LocalPort)
	if err != nil {
		return nil, nil, err
	}
	if c.SNI != "" {
		flags |= connFlagSNI
		info.SNIOff = uint32(base)       // #nosec G115 -- fixture payloads are bounded by the fixture reader
		info.SNILen = uint32(len(c.SNI)) // #nosec G115 -- fixture payloads are bounded by the fixture reader
		payload = append(payload, c.SNI...)
	}
	if c.ALPN != "" {
		flags |= connFlagALPN
		info.ALPNOff = uint32(base + len(payload)) // #nosec G115 -- fixture payloads are bounded by the fixture reader
		info.ALPNLen = uint32(len(c.ALPN))         // #nosec G115 -- fixture payloads are bounded by the fixture reader
		payload = append(payload, c.ALPN...)
	}
	if upstream != nil || c.UpstreamPort != 0 {
		if upstream == nil {
			return nil, nil, errors.New("plugindev: upstream_port requires upstream_ip")
		}
		flags |= connFlagUpstream
		copyMappedIP(info.UpstreamIP[:], upstream)
		info.UpstreamPort, err = port(c.UpstreamPort)
		if err != nil {
			return nil, nil, err
		}
	}
	info.Flags = flags | c.Flags
	return &info, payload, nil
}

func parseIP(raw string) (net.IP, error) {
	if raw == "" {
		return nil, nil
	}
	ip := net.ParseIP(raw)
	if ip == nil {
		return nil, fmt.Errorf("plugindev: invalid IP %q", raw)
	}
	return ip, nil
}

func port(value int) (uint16, error) {
	if value < 0 || value > 65535 {
		return 0, fmt.Errorf("plugindev: port %d is outside 0..65535", value)
	}
	return uint16(value), nil // #nosec G115 -- value is checked against 0..65535 above
}

// copyMappedIP stores ip as a 16-byte IPv4-mapped address, matching the
// lifecycle hook encoding. A nil IP leaves dst zeroed.
func copyMappedIP(dst []byte, ip net.IP) {
	if v4 := ip.To4(); v4 != nil {
		dst[10], dst[11] = 0xff, 0xff
		copy(dst[12:], v4)
		return
	}
	if v6 := ip.To16(); v6 != nil {
		copy(dst, v6)
	}
}

func (c *Counters) envelope() *abi4.Counters {
	return &abi4.Counters{
		IPWindow:         c.IPWindow,
		SubnetWindow:     c.SubnetWindow,
		IPConcurrent:     c.IPConcurrent,
		SubnetConcurrent: c.SubnetConcurrent,
		BanStrikes:       c.BanStrikes,
		WindowMillis:     c.WindowMillis,
	}
}

func (fx Fixture) check(res Result) error {
	if fx.Expect == nil {
		return nil
	}
	var diffs []string
	if fx.Expect.Verdict != nil && fx.Expect.Verdict.Value != res.Verdict {
		diffs = append(diffs, fmt.Sprintf("verdict: want %s, got %s",
			VerdictName(fx.Expect.Verdict.Value), VerdictName(res.Verdict)))
	}
	if fx.Expect.Mutation != nil {
		if diff := compareBytes("mutation", *fx.Expect.Mutation, res.Mutation); diff != "" {
			diffs = append(diffs, diff)
		}
	}
	if fx.Expect.BodyReplace != nil {
		if diff := compareBytes("body_replace", *fx.Expect.BodyReplace, res.BodyReplace); diff != "" {
			diffs = append(diffs, diff)
		}
	}
	if fx.Expect.State != nil {
		if diff := compareBytes("state", *fx.Expect.State, res.State); diff != "" {
			diffs = append(diffs, diff)
		}
	}
	if fx.Expect.Spans != nil {
		if diff := compareSpans(*fx.Expect.Spans, res.Spans); diff != "" {
			diffs = append(diffs, diff)
		}
	}
	if fx.Expect.HeaderOps != nil {
		if diff := compareHeaderOps(*fx.Expect.HeaderOps, res.HeaderOps); diff != "" {
			diffs = append(diffs, diff)
		}
	}
	if len(diffs) == 0 {
		return nil
	}
	name := fx.Name
	if name == "" {
		name = fx.Phase
	}
	return fmt.Errorf("fixture %q: %s", name, strings.Join(diffs, "; "))
}

func compareBytes(name string, want []byte, got *[]byte) string {
	if got == nil {
		return fmt.Sprintf("%s: want %s, got absent", name, describeBytes(want))
	}
	if !bytes.Equal(want, *got) {
		return fmt.Sprintf("%s: want %s, got %s", name, describeBytes(want), describeBytes(*got))
	}
	return ""
}

func describeBytes(b []byte) string {
	const limit = 48
	const format = "%d bytes [% x] %q"
	if len(b) <= limit {
		return fmt.Sprintf(format, len(b), b, b)
	}
	return fmt.Sprintf("%d bytes [% x...] %q...", len(b), b[:limit], b[:limit])
}

// compareSpans compares two span lists in order. It returns a mismatch
// description that names both lists, or an empty string when they are equal.
// A nil list and an empty list describe the same result.
func compareSpans(want, got []Span) string {
	if len(want) == len(got) {
		equal := true
		for i := range want {
			if want[i] != got[i] {
				equal = false
				break
			}
		}
		if equal {
			return ""
		}
	}
	return fmt.Sprintf("spans: want %s, got %s", describeSpans(want), describeSpans(got))
}

// describeSpans renders spans as fresh-payload ranges for reports.
func describeSpans(spans []Span) string {
	if len(spans) == 0 {
		return "none"
	}
	parts := make([]string, len(spans))
	for i, sp := range spans {
		parts[i] = fmt.Sprintf("%d..%d", sp.Start, sp.End)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// compareHeaderOps compares two header operation lists in order. It returns a
// mismatch description that names both lists, or an empty string when they are
// equal. A nil list and an empty list describe the same result.
func compareHeaderOps(want, got []HeaderOp) string {
	if len(want) == len(got) {
		equal := true
		for i := range want {
			if want[i] != got[i] {
				equal = false
				break
			}
		}
		if equal {
			return ""
		}
	}
	return fmt.Sprintf("header_ops: want %s, got %s", describeHeaderOps(want), describeHeaderOps(got))
}

// describeHeaderOps renders header operations as "op index" pairs for reports.
func describeHeaderOps(ops []HeaderOp) string {
	if len(ops) == 0 {
		return "none"
	}
	parts := make([]string, len(ops))
	for i, op := range ops {
		parts[i] = fmt.Sprintf("%s %d", op.Op, op.Index)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// VerdictName renders a verdict for reports: allow, deny, route N, or invalid.
func VerdictName(v abi4.Verdict) string {
	switch v {
	case abi4.VerdictAllow:
		return "allow"
	case abi4.VerdictDeny:
		return "deny"
	}
	if v >= 2 {
		return fmt.Sprintf("route %d", v-2)
	}
	return fmt.Sprintf("invalid %d", v)
}

func wrapFixture(fx Fixture, err error) error {
	if fx.Name == "" {
		return err
	}
	return fmt.Errorf("fixture %q: %w", fx.Name, err)
}
