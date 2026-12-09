package wg

// ABI v4 envelope constants. They mirror the host codec in
// internal/plugin/abi4/envelope and the Rust v4 module.
const (
	magicIn  uint32 = 0x57473445
	magicOut uint32 = 0x5747344f

	headerLen     = 24
	sectionStride = 16
	maxSections   = 8
	maxEntries    = 8192
	maxPayload    = 1 << 30
	maxOverlap    = 64
	entryLen      = 16
	startLineLen  = 24
	connInfoLen   = 80
	countersLen   = 24

	secBlob        = 1
	secIndex       = 2
	secStart       = 3
	secConn        = 4
	secState       = 5
	secMutation    = 6
	secOverlap     = 7
	secCounters    = 8
	secBodyReplace = 11
)

// Header is one name/value pair from the event.
type Header struct {
	Name  []byte
	Value []byte
}

// Headers is an indexed view of the event headers.
//
// The ABI host builds the index, so the SDK never parses a header block. A
// native test can supply plain pairs with PairsHeaders instead.
type Headers struct {
	pairs []Header
	index []byte
	blob  []byte
	base  int
}

// PairsHeaders builds a header view from plain pairs, for native tests.
func PairsHeaders(pairs []Header) Headers { return Headers{pairs: pairs} }

// EmptyHeaders returns an empty header view.
func EmptyHeaders() Headers { return Headers{} }

// Len returns the number of headers.
func (h Headers) Len() int {
	if h.pairs != nil {
		return len(h.pairs)
	}
	return len(h.index) / entryLen
}

// Get returns the header at index n.
func (h Headers) Get(n int) (Header, bool) {
	if h.pairs != nil {
		if n < 0 || n >= len(h.pairs) {
			return Header{}, false
		}
		return h.pairs[n], true
	}
	if n < 0 {
		return Header{}, false
	}
	off := n * entryLen
	if off < 0 || off+entryLen > len(h.index) {
		return Header{}, false
	}
	return h.entry(h.index[off : off+entryLen])
}

// First returns the first value whose name matches name, ignoring ASCII case.
func (h Headers) First(name []byte) ([]byte, bool) {
	for i := 0; i < h.Len(); i++ {
		header, ok := h.Get(i)
		if !ok {
			return nil, false
		}
		if equalFoldASCII(header.Name, name) {
			return header.Value, true
		}
	}
	return nil, false
}

// Count counts the headers whose name matches name, ignoring ASCII case.
func (h Headers) Count(name []byte) int {
	n := 0
	for i := 0; i < h.Len(); i++ {
		header, ok := h.Get(i)
		if !ok {
			return n
		}
		if equalFoldASCII(header.Name, name) {
			n++
		}
	}
	return n
}

// Each calls fn for every header in wire order until fn returns false.
func (h Headers) Each(fn func(Header) bool) {
	if fn == nil {
		return
	}
	if h.pairs != nil {
		for _, header := range h.pairs {
			if !fn(header) {
				return
			}
		}
		return
	}
	for i := 0; i < h.Len(); i++ {
		header, ok := h.Get(i)
		if !ok {
			return
		}
		if !fn(header) {
			return
		}
	}
}

// entry decodes one 16-byte header index entry.
func (h Headers) entry(entry []byte) (Header, bool) {
	nameLen, ok := u16At(entry, 8)
	if !ok || nameLen == 0 {
		return Header{}, false
	}
	nameOff, ok := u32At(entry, 0)
	if !ok {
		return Header{}, false
	}
	valueOff, ok := u32At(entry, 4)
	if !ok {
		return Header{}, false
	}
	valueLen, ok := u16At(entry, 10)
	if !ok {
		return Header{}, false
	}
	name, ok := h.view(nameOff, uint32(nameLen))
	if !ok {
		return Header{}, false
	}
	value, ok := h.view(valueOff, uint32(valueLen))
	if !ok {
		return Header{}, false
	}
	return Header{Name: name, Value: value}, true
}

// view resolves an absolute envelope offset against the blob this view wraps.
func (h Headers) view(offset uint32, length uint32) ([]byte, bool) {
	base := uint64(h.base)
	off := uint64(offset)
	size := uint64(length)
	blobLen := uint64(len(h.blob))
	if off < base {
		return nil, false
	}
	rel := off - base
	if rel > blobLen || size > blobLen-rel {
		return nil, false
	}
	return h.blob[rel : rel+size], true
}

// optional is view for a field where a zero length means absent: the offset is
// ignored, matching the host's treatment of empty SNI and ALPN views.
func (h Headers) optional(offset uint32, length uint32) ([]byte, bool) {
	if length == 0 {
		return nil, true
	}
	return h.view(offset, length)
}

// StartLine is the request or response start line of a header event.
type StartLine struct {
	MethodOrReason []byte
	PathOrStatus   []byte
	Version        []byte
}

// RequestLine is the parsed request start line.
type RequestLine struct {
	Method  []byte
	Target  []byte
	Version []byte
}

// ResponseLine is the parsed response start line.
type ResponseLine struct {
	Version []byte
	Status  uint16
	Reason  []byte
}

// Request converts the start line to a request line.
func (s StartLine) Request() RequestLine {
	return RequestLine{Method: s.MethodOrReason, Target: s.PathOrStatus, Version: s.Version}
}

// Response converts the start line to a response line. It fails unless the
// status field is exactly three ASCII digits in 100..599.
func (s StartLine) Response() (ResponseLine, bool) {
	if len(s.PathOrStatus) != 3 {
		return ResponseLine{}, false
	}
	status := 0
	for _, c := range s.PathOrStatus {
		if c < '0' || c > '9' {
			return ResponseLine{}, false
		}
		status = status*10 + int(c-'0')
	}
	if status < 100 || status > 599 {
		return ResponseLine{}, false
	}
	return ResponseLine{Version: s.Version, Status: uint16(status), Reason: s.MethodOrReason}, true
}

// ConnInfo is the optional connection metadata of a pre-dial event.
//
// SNI and ALPN are attacker-controlled bytes and must be treated as untrusted.
type ConnInfo struct {
	Flags        uint32
	Family       uint8
	RemoteIP     [16]byte
	LocalIP      [16]byte
	RemotePort   uint16
	LocalPort    uint16
	UpstreamPort uint16
	UpstreamIP   [16]byte
	SNI          []byte
	ALPN         []byte
}

// ConnInfo flag bits.
const (
	ConnFlagSNI           uint32 = 1
	ConnFlagALPN          uint32 = 2
	ConnFlagTLSTerminated uint32 = 4
	ConnFlagUpstream      uint32 = 8
)

// SNIPresent reports that the host observed a server name.
func (c ConnInfo) SNIPresent() bool { return c.Flags&ConnFlagSNI != 0 }

// ALPNPresent reports that the host observed an ALPN protocol list.
func (c ConnInfo) ALPNPresent() bool { return c.Flags&ConnFlagALPN != 0 }

// TLSTerminated reports that the listener terminated TLS.
func (c ConnInfo) TLSTerminated() bool { return c.Flags&ConnFlagTLSTerminated != 0 }

// UpstreamKnown reports that the upstream address is set.
func (c ConnInfo) UpstreamKnown() bool { return c.Flags&ConnFlagUpstream != 0 }

// Counters is the kernel rate-limiter snapshot of a pre-dial event.
type Counters struct {
	IPWindow         uint32
	SubnetWindow     uint32
	IPConcurrent     uint32
	SubnetConcurrent uint32
	BanStrikes       uint32
	WindowMillis     uint32
}

// Event is one parsed IN envelope.
//
// Block is the raw blob. The first OverlapLen bytes of Block are the
// already-inspected prefix; PayloadLen marks where optional SNI/ALPN metadata
// appended by the host starts. A zero Event is valid and empty.
type Event struct {
	Block        []byte
	OverlapLen   int
	Headers      Headers
	Start        StartLine
	HasStart     bool
	State        []byte
	StatePresent bool
	Conn         ConnInfo
	HasConn      bool
	Counters     Counters
	HasCounters  bool
	payloadLen   int
	payloadSet   bool
}

// PayloadLen returns the length of the blob that belongs to the event payload,
// excluding SNI and ALPN metadata appended by the host.
func (e Event) PayloadLen() int {
	if !e.payloadSet || e.payloadLen < 0 || e.payloadLen > len(e.Block) {
		return len(e.Block)
	}
	return e.payloadLen
}

// WholeBody returns the blob without appended connection metadata.
func (e Event) WholeBody() []byte { return e.Block[:e.PayloadLen()] }

// Overlap returns the already-inspected prefix of the blob.
func (e Event) Overlap() []byte {
	if e.OverlapLen <= 0 || e.OverlapLen > len(e.Block) {
		return nil
	}
	return e.Block[:e.OverlapLen]
}

// Fresh returns the bytes of the current unit that follow the inspected
// prefix, without appended connection metadata.
func (e Event) Fresh() []byte {
	if e.OverlapLen < 0 || e.OverlapLen > e.PayloadLen() {
		return nil
	}
	return e.Block[e.OverlapLen:e.PayloadLen()]
}

// envelope is the validated section table of one IN or OUT buffer.
type envelope struct {
	raw        []byte
	arenaStart int
	arenaEnd   int
	kinds      [maxSections]uint16
	offsets    [maxSections]int
	lengths    [maxSections]int
	counts     [maxSections]int
	n          int
}

// ParseEvent parses and validates one IN envelope.
//
// It returns false for any structural violation: bad magic, an unknown layout,
// an out-of-range section, an invalid overlap prefix or a malformed header
// index entry. The returned Event aliases raw and does not allocate.
func ParseEvent(raw []byte) (Event, bool) {
	env, ok := parseEnvelope(raw, magicIn)
	if !ok || env.n == 0 {
		return Event{}, false
	}
	blobOff := env.offsets[0]
	blobLen := env.lengths[0]
	if env.kinds[0] != secBlob || env.counts[0] != 0 ||
		blobOff != env.arenaStart || blobOff+blobLen > env.arenaEnd {
		return Event{}, false
	}
	blob := env.raw[blobOff : blobOff+blobLen]
	event := Event{
		Block:      blob,
		Headers:    Headers{blob: blob, base: blobOff},
		payloadLen: len(blob),
		payloadSet: true,
	}
	for i := 1; i < env.n; i++ {
		kind := env.kinds[i]
		off := env.offsets[i]
		length := env.lengths[i]
		switch kind {
		case secState:
			if env.counts[i] != 0 || off < blobOff+blobLen || off+length > env.arenaEnd {
				return Event{}, false
			}
			event.State = env.raw[off : off+length]
			event.StatePresent = true
		case secOverlap:
			if env.counts[i] != 0 || length < 4 || off < blobOff+blobLen || off+length > env.arenaEnd {
				return Event{}, false
			}
			data := env.raw[off : off+length]
			n, ok := u32At(data, 0)
			if !ok || n > maxOverlap || n > uint32(len(blob)) || length != 4+int(n) {
				return Event{}, false
			}
			if !equalBytes(data[4:4+int(n)], blob[:n]) {
				return Event{}, false
			}
			event.OverlapLen = int(n)
		case secIndex:
			if off < env.arenaEnd || env.counts[i] == 0 || env.counts[i] > maxEntries ||
				length != env.counts[i]*entryLen {
				return Event{}, false
			}
			data := env.raw[off : off+length]
			for j := 0; j < int(env.counts[i]); j++ {
				if _, ok := event.Headers.entry(data[j*entryLen : (j+1)*entryLen]); !ok {
					return Event{}, false
				}
			}
			event.Headers.index = data
		case secStart:
			if off < env.arenaEnd || env.counts[i] != 0 || length != startLineLen {
				return Event{}, false
			}
			start, ok := parseStartLine(env.raw[off:off+length], event.Headers)
			if !ok {
				return Event{}, false
			}
			event.Start = start
			event.HasStart = true
		case secConn:
			if off < env.arenaEnd || env.counts[i] != 0 || length != connInfoLen {
				return Event{}, false
			}
			conn, payload, ok := parseConnInfo(env.raw[off:off+length], event.Headers)
			if !ok {
				return Event{}, false
			}
			event.Conn = conn
			event.HasConn = true
			if payload < event.payloadLen {
				event.payloadLen = payload
			}
		case secCounters:
			if off < env.arenaEnd || env.counts[i] != 0 || length != countersLen {
				return Event{}, false
			}
			counters, ok := parseCounters(env.raw[off : off+length])
			if !ok {
				return Event{}, false
			}
			event.Counters = counters
			event.HasCounters = true
		default:
			// A future IN section is structurally validated above and skipped.
		}
	}
	return event, true
}

// parseEnvelope validates the shared 24-byte header and the section table.
func parseEnvelope(raw []byte, magic uint32) (envelope, bool) {
	var env envelope
	if len(raw) < headerLen {
		return env, false
	}
	gotMagic, ok := u32At(raw, 0)
	if !ok || gotMagic != magic {
		return env, false
	}
	version, ok := u16At(raw, 4)
	if !ok || version != 1 {
		return env, false
	}
	headLen, ok := u16At(raw, 6)
	if !ok || headLen != headerLen {
		return env, false
	}
	stride, ok := u16At(raw, 14)
	if !ok || stride != sectionStride {
		return env, false
	}
	total, ok := u32At(raw, 8)
	if !ok {
		return env, false
	}
	count, ok := u16At(raw, 12)
	if !ok {
		return env, false
	}
	base, ok := u32At(raw, 16)
	if !ok {
		return env, false
	}
	arenaLen, ok := u32At(raw, 20)
	if !ok {
		return env, false
	}
	if count > maxSections || total%8 != 0 || base%8 != 0 {
		return env, false
	}
	if uint64(total) > uint64(len(raw)) {
		return env, false
	}
	tableEnd := uint64(headerLen) + uint64(count)*sectionStride
	if tableEnd > uint64(base) {
		return env, false
	}
	if uint64(base)+uint64(arenaLen) > uint64(total) {
		return env, false
	}
	raw = raw[:total]
	prev := uint16(0)
	for i := 0; i < int(count); i++ {
		off := headerLen + i*sectionStride
		kind, ok := u16At(raw, off)
		if !ok {
			return env, false
		}
		reserved, ok := u16At(raw, off+2)
		if !ok || reserved != 0 {
			return env, false
		}
		secOff, ok := u32At(raw, off+4)
		if !ok {
			return env, false
		}
		secLen, ok := u32At(raw, off+8)
		if !ok {
			return env, false
		}
		secCount, ok := u32At(raw, off+12)
		if !ok {
			return env, false
		}
		end := uint64(secOff) + uint64(secLen)
		if kind <= prev || secLen > maxPayload || uint64(secOff) < tableEnd ||
			secOff%4 != 0 || end > uint64(total) {
			return env, false
		}
		for j := 0; j < i; j++ {
			otherEnd := uint64(env.offsets[j]) + uint64(env.lengths[j])
			if secLen != 0 && env.lengths[j] != 0 &&
				uint64(env.offsets[j]) < end && uint64(secOff) < otherEnd {
				return env, false
			}
		}
		env.kinds[i] = kind
		env.offsets[i] = int(secOff)
		env.lengths[i] = int(secLen)
		env.counts[i] = int(secCount)
		prev = kind
	}
	env.raw = raw
	env.arenaStart = int(base)
	env.arenaEnd = int(uint64(base) + uint64(arenaLen))
	env.n = int(count)
	return env, true
}

// parseStartLine decodes the 24-byte start-line struct.
func parseStartLine(raw []byte, headers Headers) (StartLine, bool) {
	field := func(offIndex, lenIndex int) ([]byte, bool) {
		off, ok := u32At(raw, offIndex)
		if !ok {
			return nil, false
		}
		length, ok := u16At(raw, lenIndex)
		if !ok {
			return nil, false
		}
		if length == 0 {
			return nil, true
		}
		return headers.view(off, uint32(length))
	}
	method, ok := field(0, 12)
	if !ok {
		return StartLine{}, false
	}
	path, ok := field(4, 14)
	if !ok {
		return StartLine{}, false
	}
	version, ok := field(8, 16)
	if !ok {
		return StartLine{}, false
	}
	return StartLine{MethodOrReason: method, PathOrStatus: path, Version: version}, true
}

// parseConnInfo decodes the 80-byte connection metadata struct. The returned
// payload length excludes the SNI and ALPN views appended after the blob.
func parseConnInfo(raw []byte, headers Headers) (ConnInfo, int, bool) {
	flags, ok := u32At(raw, 0)
	if !ok || len(raw) < connInfoLen {
		return ConnInfo{}, 0, false
	}
	var conn ConnInfo
	conn.Flags = flags
	conn.Family = raw[4]
	copy(conn.RemoteIP[:], raw[8:24])
	copy(conn.LocalIP[:], raw[24:40])
	conn.RemotePort, _ = u16At(raw, 40)
	conn.LocalPort, _ = u16At(raw, 42)
	conn.UpstreamPort, _ = u16At(raw, 44)
	copy(conn.UpstreamIP[:], raw[64:80])
	sniOff, _ := u32At(raw, 48)
	sniLen, _ := u32At(raw, 52)
	alpnOff, _ := u32At(raw, 56)
	alpnLen, _ := u32At(raw, 60)
	sni, ok := headers.optional(sniOff, sniLen)
	if !ok {
		return ConnInfo{}, 0, false
	}
	alpn, ok := headers.optional(alpnOff, alpnLen)
	if !ok {
		return ConnInfo{}, 0, false
	}
	conn.SNI = sni
	conn.ALPN = alpn

	payload := len(headers.blob)
	if sniLen != 0 {
		payload = minInt(payload, int(uint64(sniOff)-uint64(headers.base)))
	}
	if alpnLen != 0 {
		payload = minInt(payload, int(uint64(alpnOff)-uint64(headers.base)))
	}
	return conn, payload, true
}

// parseCounters decodes the 24-byte rate-limiter snapshot.
func parseCounters(raw []byte) (Counters, bool) {
	var counters Counters
	fields := []*uint32{
		&counters.IPWindow,
		&counters.SubnetWindow,
		&counters.IPConcurrent,
		&counters.SubnetConcurrent,
		&counters.BanStrikes,
		&counters.WindowMillis,
	}
	for i, field := range fields {
		value, ok := u32At(raw, i*4)
		if !ok {
			return Counters{}, false
		}
		*field = value
	}
	return counters, true
}

func u16At(raw []byte, off int) (uint16, bool) {
	if off < 0 || off+2 > len(raw) {
		return 0, false
	}
	return uint16(raw[off]) | uint16(raw[off+1])<<8, true
}

func u32At(raw []byte, off int) (uint32, bool) {
	if off < 0 || off+4 > len(raw) {
		return 0, false
	}
	return uint32(raw[off]) | uint32(raw[off+1])<<8 |
		uint32(raw[off+2])<<16 | uint32(raw[off+3])<<24, true
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
