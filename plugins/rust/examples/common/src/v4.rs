//! ABI v4 envelope codec and export glue for no-std guests.
//!
//! Offsets are absolute from the start of the envelope. IN views borrow the
//! host-written bytes for one call only; effects are serialized separately.

pub const ABI: i32 = 0x0400;
pub const CAP_BLOB: i64 = 1 << 0;
pub const CAP_HEADER_INDEX: i64 = 1 << 1;
pub const CAP_START_LINE: i64 = 1 << 2;
pub const CAP_CONN_INFO: i64 = 1 << 3;
pub const CAP_STATE_IN: i64 = 1 << 4;
pub const CAP_STATE_OUT: i64 = 1 << 5;
pub const CAP_OPAQUE: i64 = 1 << 6;
pub const CAP_MUTATION: i64 = 1 << 7;
pub const CAP_LIFECYCLE: i64 = 1 << 8;
pub const CAP_SPANS: i64 = 1 << 9;
pub const CAP_HEADER_OPS: i64 = 1 << 10;
pub const CAP_OVERLAP: i64 = 1 << 11;
pub const CAP_RATE_COUNTERS: i64 = 1 << 12;
pub const CAP_SSE_EVENTS: i64 = 1 << 13;
pub const CAP_BODY_REPLACE: i64 = 1 << 14;
pub const CAP_HTTP_HEADERS: i64 = CAP_HEADER_INDEX | CAP_START_LINE;

pub const ALLOW: i32 = 0;
pub const DENY: i32 = 1;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[repr(i32)]
pub enum Phase {
    RequestHeaders = 1,
    RequestBody = 2,
    ResponseHeaders = 3,
    ResponseBody = 4,
    Opaque = 5,
    /// One complete text/event-stream event of the response body (phase 6).
    SseEvent = 6,
}

impl TryFrom<i32> for Phase {
    type Error = ();

    fn try_from(raw: i32) -> Result<Self, Self::Error> {
        match raw {
            1 => Ok(Self::RequestHeaders),
            2 => Ok(Self::RequestBody),
            3 => Ok(Self::ResponseHeaders),
            4 => Ok(Self::ResponseBody),
            5 => Ok(Self::Opaque),
            6 => Ok(Self::SseEvent),
            _ => Err(()),
        }
    }
}

#[derive(Clone, Copy, Debug)]
pub struct Flags(u32);

impl Flags {
    pub const FIRST: Self = Self(1);
    pub const LAST: Self = Self(2);
    pub const TRUNCATED: Self = Self(4);
    pub const CLIENT_TO_SERVER: Self = Self(8);
    pub const SERVER_TO_CLIENT: Self = Self(16);

    pub fn contains(self, flag: Self) -> bool {
        self.0 & flag.0 == flag.0
    }

    /// Raw flag bits as received from the host. The SDK uses it to rebuild its
    /// own flag view without matching each bit.
    pub const fn bits(self) -> u32 {
        self.0
    }
}

#[derive(Clone, Copy, Debug)]
pub struct Call {
    pub conn_id: u64,
    pub phase: Phase,
    pub flags: Flags,
}

const MAGIC_IN: u32 = 0x5747_3445;
const MAGIC_OUT: u32 = 0x5747_344f;
const HDR_LEN: usize = 24;
const SEC_STRIDE: usize = 16;
const MAX_SECTIONS: usize = 8;
const MAX_ENTRIES: usize = 8192;
const MAX_PAYLOAD: usize = 1 << 30;
const MAX_OVERLAP: usize = 64;
/// Maximum number of records in one OUT section 9 (spans) payload.
pub const MAX_SPANS: usize = 128;
/// Maximum length in bytes of one span record.
pub const MAX_SPAN_LEN: usize = 1024;
/// Maximum number of records in one OUT section 10 (header ops) payload.
pub const MAX_HEADER_OPS: usize = 128;
const SPAN_RECORD: usize = 8;
const HEADER_OP_RECORD: usize = 4;
const ENTRY_LEN: usize = 16;
const START_LEN: usize = 24;
const CONN_LEN: usize = 80;
const COUNTERS_LEN: usize = 24;
const SEC_BLOB: u16 = 1;
const SEC_INDEX: u16 = 2;
const SEC_START: u16 = 3;
const SEC_CONN: u16 = 4;
const SEC_STATE: u16 = 5;
const SEC_MUTATION: u16 = 6;
const SEC_OVERLAP: u16 = 7;
const SEC_COUNTERS: u16 = 8;
const SEC_SPANS: u16 = 9;
const SEC_HEADER_OPS: u16 = 10;
const SEC_BODY_REPLACE: u16 = 11;

fn view(raw: &[u8], offset: usize, len: usize) -> Option<&[u8]> {
    raw.get(offset..offset.checked_add(len)?)
}

fn u16_at(raw: &[u8], offset: usize) -> Option<u16> {
    Some(u16::from_le_bytes(view(raw, offset, 2)?.try_into().ok()?))
}

fn u32_at(raw: &[u8], offset: usize) -> Option<usize> {
    Some(u32::from_le_bytes(view(raw, offset, 4)?.try_into().ok()?) as usize)
}

#[derive(Clone, Copy, Default)]
struct Section {
    kind: u16,
    offset: usize,
    len: usize,
    count: usize,
}

struct Envelope<'a> {
    raw: &'a [u8],
    arena: core::ops::Range<usize>,
    sections: [Section; MAX_SECTIONS],
    count: usize,
}

impl<'a> Envelope<'a> {
    fn parse(raw: &'a [u8], magic: u32) -> Option<Self> {
        if u32_at(raw, 0)? != magic as usize
            || u16_at(raw, 4)? != 1
            || u16_at(raw, 6)? as usize != HDR_LEN
            || u16_at(raw, 14)? as usize != SEC_STRIDE
        {
            return None;
        }
        let total = u32_at(raw, 8)?;
        let count = u16_at(raw, 12)? as usize;
        let base = u32_at(raw, 16)?;
        let arena_end = base.checked_add(u32_at(raw, 20)?)?;
        let table_end = HDR_LEN + count * SEC_STRIDE;
        if count > MAX_SECTIONS
            || total % 8 != 0
            || base % 8 != 0
            || table_end > base
            || arena_end > total
        {
            return None;
        }
        let raw = raw.get(..total)?;
        let mut sections = [Section::default(); MAX_SECTIONS];
        let mut prev = 0;
        for i in 0..count {
            let off = HDR_LEN + i * SEC_STRIDE;
            let entry = Section {
                kind: u16_at(raw, off)?,
                offset: u32_at(raw, off + 4)?,
                len: u32_at(raw, off + 8)?,
                count: u32_at(raw, off + 12)?,
            };
            let end = entry.offset.checked_add(entry.len)?;
            if entry.kind <= prev
                || u16_at(raw, off + 2)? != 0
                || entry.len > MAX_PAYLOAD
                || entry.offset < table_end
                || entry.offset % 4 != 0
                || end > total
                || sections[..i].iter().any(|other| {
                    entry.len != 0
                        && other.len != 0
                        && other.offset < end
                        && entry.offset < other.offset + other.len
                })
            {
                return None;
            }
            sections[i] = entry;
            prev = entry.kind;
        }
        Some(Self {
            raw,
            arena: base..arena_end,
            sections,
            count,
        })
    }

    fn section_bytes(&self, s: Section) -> &'a [u8] {
        &self.raw[s.offset..s.offset + s.len]
    }
}

#[derive(Clone, Copy)]
struct Blob<'a> {
    base: usize,
    bytes: &'a [u8],
}

impl<'a> Blob<'a> {
    fn get(self, offset: usize, len: usize) -> Option<&'a [u8]> {
        view(self.bytes, offset.checked_sub(self.base)?, len)
    }

    fn optional(self, offset: usize, len: usize) -> Option<&'a [u8]> {
        if len == 0 {
            Some(&[])
        } else {
            self.get(offset, len)
        }
    }
}

/// Validated, zero-copy IN views. A missing state section is distinct from
/// a present, zero-byte section.
pub struct Event<'a> {
    blob: Blob<'a>,
    state: Option<&'a [u8]>,
    headers: HeaderIndex<'a>,
    start: Option<StartLine<'a>>,
    conn: Option<ConnInfo<'a>>,
    counters: Option<Counters>,
    overlap: &'a [u8],
    overlap_len: usize,
    payload_len: usize,
}

/// Connection metadata from IN section 4. It is sent only to guests declaring
/// `CAP_CONN_INFO` and only on pre-dial events (`once` and request headers).
/// SNI and ALPN are attacker-controlled bytes: treat them as untrusted.
///
/// In passthrough mode `alpn` is the client's raw ALPN extension body: a
/// two-byte list length followed by one-byte-length protocol entries. When the
/// listener terminates TLS, `alpn` is the single negotiated protocol.
#[derive(Clone, Copy)]
pub struct ConnInfo<'a> {
    pub flags: u32,
    pub family: u8,
    pub remote_port: u16,
    pub local_port: u16,
    pub sni: &'a [u8],
    pub alpn: &'a [u8],
}

impl ConnInfo<'_> {
    pub const FLAG_SNI: u32 = 1;
    pub const FLAG_ALPN: u32 = 2;
    pub const FLAG_TLS_TERMINATED: u32 = 4;
    pub const FLAG_UPSTREAM_KNOWN: u32 = 8;

    pub fn sni_present(self) -> bool {
        self.flags & Self::FLAG_SNI != 0
    }

    pub fn alpn_present(self) -> bool {
        self.flags & Self::FLAG_ALPN != 0
    }

    pub fn tls_terminated(self) -> bool {
        self.flags & Self::FLAG_TLS_TERMINATED != 0
    }

    pub fn upstream_known(self) -> bool {
        self.flags & Self::FLAG_UPSTREAM_KNOWN != 0
    }
}

/// Kernel rate-limit snapshot from IN section 8. Sent only to guests declaring
/// `CAP_RATE_COUNTERS` and only on pre-dial events. The kernel limit check runs
/// before the plugin, so these values can only support a stricter decision.
#[derive(Clone, Copy, Default, Eq, PartialEq)]
pub struct Counters {
    pub ip_window: u32,
    pub subnet_window: u32,
    pub ip_concurrent: u32,
    pub subnet_concurrent: u32,
    pub ban_strikes: u32,
    pub window_ms: u32,
}

impl<'a> Event<'a> {
    pub fn parse(raw: &'a [u8]) -> Option<Self> {
        let env = Envelope::parse(raw, MAGIC_IN)?;
        let s = env.sections[0];
        if s.kind != SEC_BLOB
            || s.count != 0
            || s.offset != env.arena.start
            || s.offset + s.len > env.arena.end
        {
            return None;
        }
        let blob = Blob {
            base: s.offset,
            bytes: env.section_bytes(s),
        };
        let mut event = Self {
            blob,
            state: None,
            headers: HeaderIndex { bytes: &[], blob },
            start: None,
            conn: None,
            counters: None,
            overlap: &[],
            overlap_len: 0,
            payload_len: blob.bytes.len(),
        };
        for &s in &env.sections[1..env.count] {
            let data = env.section_bytes(s);
            match s.kind {
                SEC_STATE => {
                    if s.count != 0
                        || s.offset < blob.base + blob.bytes.len()
                        || s.offset + s.len > env.arena.end
                    {
                        return None;
                    }
                    event.state = Some(data);
                }
                SEC_OVERLAP => {
                    if s.count != 0
                        || s.len < 4
                        || s.offset < blob.base + blob.bytes.len()
                        || s.offset + s.len > env.arena.end
                    {
                        return None;
                    }
                    let n = u32_at(data, 0)?;
                    if n > MAX_OVERLAP || n > blob.bytes.len() || s.len != 4 + n {
                        return None;
                    }
                    if data.get(4..)? != blob.bytes.get(..n)? {
                        return None;
                    }
                    event.overlap = data.get(4..4 + n)?;
                    event.overlap_len = n;
                }
                SEC_INDEX => {
                    if s.offset < env.arena.end
                        || s.count == 0
                        || s.count > MAX_ENTRIES
                        || s.len != s.count * ENTRY_LEN
                    {
                        return None;
                    }
                    for entry in data.chunks_exact(ENTRY_LEN) {
                        entry_fields(entry, blob)?;
                    }
                    event.headers.bytes = data;
                }
                SEC_START => {
                    if s.offset < env.arena.end || s.count != 0 || s.len != START_LEN {
                        return None;
                    }
                    let field =
                        |off, len| blob.optional(u32_at(data, off)?, u16_at(data, len)? as usize);
                    event.start = Some(StartLine {
                        method_or_reason: field(0, 12)?,
                        path_or_status: field(4, 14)?,
                        version: field(8, 16)?,
                    });
                }
                SEC_CONN => {
                    if s.offset < env.arena.end || s.count != 0 || s.len != CONN_LEN {
                        return None;
                    }
                    let sni_off = u32_at(data, 48)?;
                    let sni_len = u32_at(data, 52)?;
                    let alpn_off = u32_at(data, 56)?;
                    let alpn_len = u32_at(data, 60)?;
                    let sni = blob.optional(sni_off, sni_len)?;
                    let alpn = blob.optional(alpn_off, alpn_len)?;
                    // The payload ends where the first non-empty metadata view
                    // starts, so a guest scanning the blob can skip SNI/ALPN.
                    let mut payload = blob.bytes.len();
                    if sni_len != 0 {
                        payload = payload.min(sni_off.checked_sub(blob.base)?);
                    }
                    if alpn_len != 0 {
                        payload = payload.min(alpn_off.checked_sub(blob.base)?);
                    }
                    event.payload_len = payload;
                    event.conn = Some(ConnInfo {
                        flags: u32_at(data, 0)? as u32,
                        family: *data.get(4)?,
                        remote_port: u16_at(data, 40)?,
                        local_port: u16_at(data, 42)?,
                        sni,
                        alpn,
                    });
                }
                SEC_COUNTERS => {
                    if s.offset < env.arena.end || s.count != 0 || s.len != COUNTERS_LEN {
                        return None;
                    }
                    event.counters = Some(Counters {
                        ip_window: u32_at(data, 0)? as u32,
                        subnet_window: u32_at(data, 4)? as u32,
                        ip_concurrent: u32_at(data, 8)? as u32,
                        subnet_concurrent: u32_at(data, 12)? as u32,
                        ban_strikes: u32_at(data, 16)? as u32,
                        window_ms: u32_at(data, 20)? as u32,
                    });
                }
                _ => {} // future IN section types, already checked structurally
            }
        }
        Some(event)
    }

    pub fn blob(&self) -> &'a [u8] {
        self.blob.bytes
    }

    /// Number of leading blob bytes that were already forwarded in an earlier
    /// body unit. Zero when the listener has no `overlap_bytes` or the event is
    /// the first unit of a message.
    pub const fn overlap_len(&self) -> usize {
        self.overlap_len
    }

    /// The already-inspected prefix of the body event. It is the same byte
    /// sequence the guest was shown at the end of the previous unit, so a
    /// policy can match across the boundary without keeping its own tail. A
    /// replacement applied to an earlier unit changes what the peer receives,
    /// never these bytes. The prefix is never forwarded again.
    pub const fn overlap(&self) -> &'a [u8] {
        self.overlap
    }

    /// The fresh bytes of the event: `blob()[overlap_len()..]`. This is the
    /// part the proxy will forward after an allow verdict.
    pub fn fresh(&self) -> &'a [u8] {
        &self.blob.bytes[self.overlap_len..]
    }

    /// The complete message body of one `body_mode: buffered` body event.
    /// The host emits exactly one `First | Last` body event per message, so
    /// the payload view is the whole body, not a bounded chunk.
    pub fn whole_body(&self) -> &'a [u8] {
        &self.blob.bytes[..self.payload_len]
    }

    pub fn state(&self) -> Option<&'a [u8]> {
        self.state
    }

    /// Connection metadata from section 4. Present only on pre-dial events and
    /// only when the guest declares `CAP_CONN_INFO`.
    pub fn conn(&self) -> Option<ConnInfo<'a>> {
        self.conn
    }

    /// Kernel rate-limit snapshot from section 8. Present only on pre-dial
    /// events and only when the guest declares `CAP_RATE_COUNTERS`.
    pub fn counters(&self) -> Option<Counters> {
        self.counters
    }

    /// Byte length of the payload blob without the appended SNI and ALPN views.
    /// Equal to min(SNIOff, ALPNOff) over the views the host actually sent, or
    /// the whole blob when there is no connection metadata.
    pub fn payload_len(&self) -> usize {
        self.payload_len
    }

    pub fn headers(&self) -> HeaderIndex<'a> {
        self.headers
    }

    /// Available on `Phase::RequestHeaders`.
    pub fn request_line(&self) -> Option<RequestLine<'a>> {
        let start = self.start.as_ref()?;
        Some(RequestLine {
            method: start.method_or_reason,
            target: start.path_or_status,
            version: start.version,
        })
    }

    /// Available on `Phase::ResponseHeaders`.
    pub fn response_line(&self) -> Option<ResponseLine<'a>> {
        let start = self.start.as_ref()?;
        if start.path_or_status.len() != 3 {
            return None;
        }
        let status = crate::parse_u16(start.path_or_status)?;
        if !(100..=599).contains(&status) {
            return None;
        }
        Some(ResponseLine {
            version: start.version,
            status,
            reason: start.method_or_reason,
        })
    }
}

struct StartLine<'a> {
    method_or_reason: &'a [u8],
    path_or_status: &'a [u8],
    version: &'a [u8],
}

#[derive(Clone, Copy)]
pub struct RequestLine<'a> {
    pub method: &'a [u8],
    pub target: &'a [u8],
    pub version: &'a [u8],
}

#[derive(Clone, Copy)]
pub struct ResponseLine<'a> {
    pub version: &'a [u8],
    pub status: u16,
    pub reason: &'a [u8],
}

#[derive(Clone, Copy)]
pub struct HeaderIndex<'a> {
    bytes: &'a [u8],
    blob: Blob<'a>,
}

fn entry_fields<'a>(entry: &[u8], blob: Blob<'a>) -> Option<(&'a [u8], &'a [u8])> {
    let name_len = u16_at(entry, 8)? as usize;
    if name_len == 0 {
        return None;
    }
    Some((
        blob.get(u32_at(entry, 0)?, name_len)?,
        blob.get(u32_at(entry, 4)?, u16_at(entry, 10)? as usize)?,
    ))
}

impl<'a> HeaderIndex<'a> {
    pub fn get(self, n: usize) -> Option<(&'a [u8], &'a [u8])> {
        entry_fields(
            view(self.bytes, n.checked_mul(ENTRY_LEN)?, ENTRY_LEN)?,
            self.blob,
        )
    }

    pub fn iter(self) -> impl Iterator<Item = (&'a [u8], &'a [u8])> {
        self.bytes
            .chunks_exact(ENTRY_LEN)
            .filter_map(move |entry| entry_fields(entry, self.blob))
    }

    pub fn first(self, name: &[u8]) -> Option<&'a [u8]> {
        self.iter()
            .find(|(key, _)| key.eq_ignore_ascii_case(name))
            .map(|(_, value)| value)
    }

    pub fn count(self, name: &[u8]) -> usize {
        self.iter()
            .filter(|(key, _)| key.eq_ignore_ascii_case(name))
            .count()
    }
}

/// Header operation code for [`HeaderOp`]: overwrite the value bytes with the
/// kernel mask byte, keeping the head length unchanged.
pub const HEADER_OP_MASK: u8 = 1;
/// Header operation code for [`HeaderOp`]: remove the complete header line,
/// name through value and CRLF.
pub const HEADER_OP_DROP: u8 = 2;

/// One record of OUT section 10: an operation on one header index entry.
///
/// The kernel rebuilds the head and re-parses it before forwarding. `index`
/// addresses an entry of the header index built from that head; whether the
/// name may be masked or dropped is decided by the kernel, not by this codec.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct HeaderOp {
    /// Operation code: [`HEADER_OP_MASK`] or [`HEADER_OP_DROP`].
    pub op: u8,
    /// Header index entry the operation applies to.
    pub index: u16,
}

impl HeaderOp {
    /// Returns a mask operation for the header at `index`.
    pub const fn mask(index: u16) -> Self {
        Self {
            op: HEADER_OP_MASK,
            index,
        }
    }

    /// Returns a drop operation for the header at `index`.
    pub const fn drop(index: u16) -> Self {
        Self {
            op: HEADER_OP_DROP,
            index,
        }
    }
}

/// The OUT window for the current invocation.
pub struct Output<'a> {
    buf: &'a mut [u8],
}

impl Output<'_> {
    /// A `None` state keeps the previous state; `Some(&[])` clears it.
    /// Check the result: a replacement or state that does not fit isn't sent.
    pub fn write(&mut self, mutation: Option<&[u8]>, state: Option<&[u8]>) -> bool {
        encode_output(self.buf, mutation, state).is_some()
    }

    /// The complete OUT window. Higher-level SDKs encode their effects here
    /// with [`encode_output`] or [`encode_body_replace`]; bytes written
    /// directly are not validated.
    pub fn window(&mut self) -> &mut [u8] {
        self.buf
    }

    /// Replaces the complete message body of a buffered message. Requires
    /// `CAP_BODY_REPLACE` and a listener with `body_mode: buffered`. The kernel
    /// recomputes `Content-Length`; the replacement may differ in length from
    /// the original. Check the result: a body that does not fit the OUT window
    /// isn't sent.
    pub fn body_replace(&mut self, body: &[u8]) -> bool {
        encode_body_replace(self.buf, body).is_some()
    }

    /// Marks body ranges to mask in place through OUT section 9. Each record is
    /// `(offset, len)` inside the event body; the kernel preserves the length.
    /// Requires `CAP_SPANS` and a listener with `mutation_policy: redact`.
    /// Check the result: invalid records or a section that does not fit the
    /// OUT window aren't sent.
    pub fn spans(&mut self, spans: &[(u32, u32)]) -> bool {
        encode_output_ex(
            self.buf,
            &Effects {
                state: None,
                mutation: None,
                spans: Some(spans),
                body_replace: None,
                header_ops: None,
            },
        )
        .is_some()
    }

    /// Applies mask and drop operations to the current head through OUT
    /// section 10. Requires `CAP_HEADER_OPS` and a listener with header ops
    /// enabled. At most [`MAX_HEADER_OPS`] records are allowed, and every
    /// [`HeaderOp::op`] must be [`HEADER_OP_MASK`] or [`HEADER_OP_DROP`].
    /// Header ops cannot be combined with mutation, spans or body replacement.
    /// An empty slice is a present, empty section. Check the result: invalid
    /// operations or a section that does not fit the OUT window aren't sent.
    pub fn header_ops(&mut self, ops: &[HeaderOp]) -> bool {
        encode_output_ex(
            self.buf,
            &Effects {
                state: None,
                mutation: None,
                spans: None,
                body_replace: None,
                header_ops: Some(ops),
            },
        )
        .is_some()
    }
}

fn align(n: usize, boundary: usize) -> Option<usize> {
    Some(n.checked_add(boundary - 1)? & !(boundary - 1))
}

fn put16(dst: &mut [u8], off: usize, n: u16) {
    dst[off..off + 2].copy_from_slice(&n.to_le_bytes());
}

fn put32(dst: &mut [u8], off: usize, n: usize) {
    dst[off..off + 4].copy_from_slice(&(n as u32).to_le_bytes());
}

fn put_header(dst: &mut [u8], magic: u32, total: usize, count: usize, arena: usize, len: usize) {
    put32(dst, 0, magic as usize);
    put16(dst, 4, 1);
    put16(dst, 6, HDR_LEN as u16);
    put32(dst, 8, total);
    put16(dst, 12, count as u16);
    put16(dst, 14, SEC_STRIDE as u16);
    put32(dst, 16, arena);
    put32(dst, 20, len);
}

fn put_section(dst: &mut [u8], i: usize, kind: u16, offset: usize, len: usize, count: usize) {
    let base = HDR_LEN + i * SEC_STRIDE;
    put16(dst, base, kind);
    put32(dst, base + 4, offset);
    put32(dst, base + 8, len);
    put32(dst, base + 12, count);
}

/// Effects of one invocation. Sections are serialized in ascending kind order:
/// state (5), mutation (6), spans (9), header ops (10), body replacement (11).
/// Mutation and body replacement are mutually exclusive, and spans cannot be
/// combined with either. Header ops cannot be combined with mutation, spans or
/// body replacement.
#[derive(Clone, Copy, Default)]
pub struct Effects<'a> {
    /// Next state slot value (section 5); `Some(&[])` clears it.
    pub state: Option<&'a [u8]>,
    /// Same-length replacement of the whole body chunk (section 6).
    pub mutation: Option<&'a [u8]>,
    /// Redaction ranges `(offset, len)` inside the event body (section 9).
    pub spans: Option<&'a [(u32, u32)]>,
    /// Mask and drop operations on the current head (section 10).
    pub header_ops: Option<&'a [HeaderOp]>,
    /// Whole-message body replacement (section 11).
    pub body_replace: Option<&'a [u8]>,
}

/// Writes a complete OUT envelope for the supplied effects without touching
/// the destination on failure.
///
/// Returns `None` when mutation and body replacement are both present, when
/// spans are combined with either of them, when header ops are combined with
/// mutation, spans or body replacement, when a span or header op record is
/// invalid, or when the destination is too small.
pub fn encode_output_ex(dst: &mut [u8], effects: &Effects<'_>) -> Option<usize> {
    if effects.mutation.is_some() && effects.body_replace.is_some() {
        return None;
    }
    if effects.spans.is_some() && (effects.mutation.is_some() || effects.body_replace.is_some()) {
        return None;
    }
    if effects.header_ops.is_some()
        && (effects.mutation.is_some() || effects.spans.is_some() || effects.body_replace.is_some())
    {
        return None;
    }
    let spans = match effects.spans {
        Some(spans) => {
            validate_spans(spans)?;
            Some(Payload::Spans(spans))
        }
        None => None,
    };
    let header_ops = match effects.header_ops {
        Some(ops) => {
            validate_header_ops(ops)?;
            Some(Payload::HeaderOps(ops))
        }
        None => None,
    };
    encode_effects(
        dst,
        &[
            (SEC_STATE, effects.state.map(Payload::Bytes)),
            (SEC_MUTATION, effects.mutation.map(Payload::Bytes)),
            (SEC_SPANS, spans),
            (SEC_HEADER_OPS, header_ops),
            (SEC_BODY_REPLACE, effects.body_replace.map(Payload::Bytes)),
        ],
    )
}

/// Writes a complete OUT envelope with an optional same-length mutation and
/// optional state.
pub fn encode_output(
    dst: &mut [u8],
    mutation: Option<&[u8]>,
    state: Option<&[u8]>,
) -> Option<usize> {
    encode_output_ex(
        dst,
        &Effects {
            state,
            mutation,
            spans: None,
            body_replace: None,
            header_ops: None,
        },
    )
}

/// Writes an OUT envelope with one whole-body replacement. The section order
/// stays ascending: body replacement is kind 11.
pub fn encode_body_replace(dst: &mut [u8], body: &[u8]) -> Option<usize> {
    encode_output_ex(
        dst,
        &Effects {
            state: None,
            mutation: None,
            spans: None,
            body_replace: Some(body),
            header_ops: None,
        },
    )
}

/// One section payload: raw bytes, `(offset, len)` span records, or header-op
/// records.
#[derive(Clone, Copy)]
enum Payload<'a> {
    Bytes(&'a [u8]),
    Spans(&'a [(u32, u32)]),
    HeaderOps(&'a [HeaderOp]),
}

impl Payload<'_> {
    fn len(self) -> usize {
        match self {
            Self::Bytes(bytes) => bytes.len(),
            Self::Spans(spans) => spans.len() * SPAN_RECORD,
            Self::HeaderOps(ops) => ops.len() * HEADER_OP_RECORD,
        }
    }

    fn write(self, dst: &mut [u8]) {
        match self {
            Self::Bytes(bytes) => dst[..bytes.len()].copy_from_slice(bytes),
            Self::Spans(spans) => {
                for (i, &(off, len)) in spans.iter().enumerate() {
                    put32(dst, i * SPAN_RECORD, off as usize);
                    put32(dst, i * SPAN_RECORD + 4, len as usize);
                }
            }
            Self::HeaderOps(ops) => {
                for (i, op) in ops.iter().enumerate() {
                    // The reserved byte stays zero because encode_effects
                    // clears the destination before writing.
                    dst[i * HEADER_OP_RECORD] = op.op;
                    put16(dst, i * HEADER_OP_RECORD + 2, op.index);
                }
            }
        }
    }
}

/// Checks the span count and record lengths the codec can bound without a
/// body: at most [`MAX_SPANS`] records, each between 1 and [`MAX_SPAN_LEN`]
/// bytes and not overflowing a `u32` end offset.
fn validate_spans(spans: &[(u32, u32)]) -> Option<()> {
    if spans.len() > MAX_SPANS {
        return None;
    }
    for &(off, len) in spans {
        if len == 0 || len as usize > MAX_SPAN_LEN || off.checked_add(len).is_none() {
            return None;
        }
    }
    Some(())
}

/// Checks the header-op count and operation codes the codec can bound without
/// a head: at most [`MAX_HEADER_OPS`] records, each naming [`HEADER_OP_MASK`]
/// or [`HEADER_OP_DROP`]. Header bounds and protected names belong to the
/// kernel.
fn validate_header_ops(ops: &[HeaderOp]) -> Option<()> {
    if ops.len() > MAX_HEADER_OPS {
        return None;
    }
    if ops
        .iter()
        .any(|op| op.op != HEADER_OP_MASK && op.op != HEADER_OP_DROP)
    {
        return None;
    }
    Some(())
}

/// Writes the effects in the supplied ascending kind order. A present effect
/// with an empty slice is serialized as a zero-length section.
fn encode_effects(dst: &mut [u8], effects: &[(u16, Option<Payload<'_>>)]) -> Option<usize> {
    let count = effects.iter().filter(|(_, data)| data.is_some()).count();
    let arena = align(HDR_LEN + count * SEC_STRIDE, 8)?;
    let mut end = arena;
    for payload in effects.iter().filter_map(|(_, data)| *data) {
        end = align(end, 4)?.checked_add(payload.len())?;
    }
    if end - arena > MAX_PAYLOAD {
        return None;
    }
    let total = align(end, 8)?;
    let dst = dst.get_mut(..total)?;
    dst.fill(0);
    put_header(dst, MAGIC_OUT, total, count, arena, end - arena);
    let mut off = arena;
    for (i, (kind, payload)) in effects
        .iter()
        .filter_map(|(kind, data)| Some((*kind, (*data)?)))
        .enumerate()
    {
        off = align(off, 4)?;
        put_section(dst, i, kind, off, payload.len(), 0);
        payload.write(&mut dst[off..off + payload.len()]);
        off += payload.len();
    }
    Some(total)
}

#[cfg(target_arch = "wasm32")]
mod guest {
    use super::*;

    // The host's default IN capacity is 40 KiB and the OUT capacity is 4 KiB;
    // the exported IN window must cover both capacities in the ABI contract.
    pub const IN_LEN: usize = 44 * 1024;
    pub const OUT_LEN: usize = 4 * 1024;
    static mut IN_WINDOW: [u8; IN_LEN] = [0; IN_LEN];
    static mut OUT_WINDOW: [u8; OUT_LEN] = [0; OUT_LEN];

    pub fn buf_ptr() -> i32 {
        core::ptr::addr_of_mut!(IN_WINDOW) as i32
    }

    pub fn out_ptr() -> i32 {
        core::ptr::addr_of_mut!(OUT_WINDOW) as i32
    }

    /// # Safety
    /// The host owns window writes and serializes invocations of each guest.
    /// The handler may not reenter the ABI while these window borrows are live.
    pub unsafe fn invoke<F>(
        conn_id: i64,
        phase: i32,
        flags: i32,
        ptr: i32,
        len: i32,
        handler: F,
    ) -> i64
    where
        F: for<'a> FnOnce(Call, Event<'a>, &mut Output<'a>) -> i32,
    {
        unsafe {
            invoke_window(
                core::ptr::addr_of_mut!(IN_WINDOW).cast(),
                IN_LEN,
                core::ptr::addr_of_mut!(OUT_WINDOW).cast(),
                OUT_LEN,
                conn_id,
                phase,
                flags,
                ptr,
                len,
                handler,
            )
        }
    }

    /// Invokes the handler against caller-owned IN and OUT windows. It is the
    /// shared body of `invoke` and of [`crate::wg_v4_plugin_window!`], which
    /// sizes both windows for a buffered message.
    ///
    /// # Safety
    /// The pointers must address non-overlapping writable windows inside Wasm
    /// linear memory, and the host must serialize calls per instance.
    #[allow(clippy::too_many_arguments)]
    pub unsafe fn invoke_window<F>(
        in_ptr: *mut u8,
        in_len: usize,
        out_ptr: *mut u8,
        out_len: usize,
        conn_id: i64,
        phase: i32,
        flags: i32,
        ptr: i32,
        len: i32,
        handler: F,
    ) -> i64
    where
        F: for<'a> FnOnce(Call, Event<'a>, &mut Output<'a>) -> i32,
    {
        if ptr as usize != in_ptr as usize || len < 0 || len as usize > in_len || flags & !31 != 0 {
            return DENY as i64;
        }
        let Ok(phase) = Phase::try_from(phase) else {
            return DENY as i64;
        };
        let raw = unsafe { core::slice::from_raw_parts(in_ptr.cast(), len as usize) };
        let Some(event) = Event::parse(raw) else {
            return DENY as i64;
        };
        let buf = unsafe { core::slice::from_raw_parts_mut(out_ptr, out_len) };
        handler(
            Call {
                conn_id: conn_id as u64,
                phase,
                flags: Flags(flags as u32),
            },
            event,
            &mut Output { buf },
        ) as i64
    }
}

#[cfg(target_arch = "wasm32")]
#[doc(hidden)]
pub use guest::{buf_ptr, invoke, invoke_window, out_ptr, IN_LEN, OUT_LEN};

/// Exports metadata shared by lifecycle and event modules, and aborts on panic.
#[macro_export]
macro_rules! wg_v4_metadata {
    ($caps:expr) => {
        #[no_mangle]
        pub extern "C" fn wg_abi() -> i32 {
            $crate::v4::ABI
        }
        #[no_mangle]
        pub extern "C" fn wg_caps() -> i64 {
            $caps
        }
        #[panic_handler]
        fn panic(_: &core::panic::PanicInfo) -> ! {
            core::arch::wasm32::unreachable()
        }
    };
}

/// Exports a v4 event handler and fixed windows. The handler receives
/// `(Call, Event<'_>, &mut Output<'_>)` and returns a low-32-bit verdict.
#[macro_export]
macro_rules! wg_v4_plugin {
    ($caps:expr, $handler:path) => {
        $crate::wg_v4_metadata!($caps | $crate::v4::CAP_BLOB);
        #[no_mangle]
        pub extern "C" fn wg_buf_ptr() -> i32 {
            $crate::v4::buf_ptr()
        }
        #[no_mangle]
        pub extern "C" fn wg_buf_len() -> i32 {
            $crate::v4::IN_LEN as i32
        }
        #[no_mangle]
        pub extern "C" fn wg_out_ptr() -> i32 {
            $crate::v4::out_ptr()
        }
        #[no_mangle]
        pub extern "C" fn wg_out_len() -> i32 {
            $crate::v4::OUT_LEN as i32
        }
        /// # Safety
        /// The host must invoke at most one ABI call per Wasm instance at a time.
        #[no_mangle]
        pub unsafe extern "C" fn on_event(
            conn_id: i64,
            phase: i32,
            flags: i32,
            ptr: i32,
            len: i32,
        ) -> i64 {
            unsafe { $crate::v4::invoke(conn_id, phase, flags, ptr, len, $handler) }
        }
    };
}

/// Exports a v4 event handler with caller-sized IN and OUT windows. It is the
/// buffered counterpart of [`wg_v4_plugin!`]: a whole-message replacement must
/// fit OUT, and the IN window must hold the complete message, so both sizes are
/// chosen by the guest rather than fixed at 44 KiB and 4 KiB.
///
/// Invoke the macro only for `target_arch = "wasm32"`: it exports a panic
/// handler, and native `cargo test` links the standard library handler.
#[macro_export]
macro_rules! wg_v4_plugin_window {
    ($caps:expr, $handler:path, $in_len:expr, $out_len:expr) => {
        $crate::wg_v4_metadata!($caps | $crate::v4::CAP_BLOB);
        #[cfg(target_arch = "wasm32")]
        mod __wg_windows {
            static mut IN_WINDOW: [u8; $in_len] = [0; $in_len];
            static mut OUT_WINDOW: [u8; $out_len] = [0; $out_len];

            pub(super) fn in_base() -> *mut u8 {
                core::ptr::addr_of_mut!(IN_WINDOW).cast()
            }

            pub(super) fn out_base() -> *mut u8 {
                core::ptr::addr_of_mut!(OUT_WINDOW).cast()
            }

            pub(super) fn in_ptr() -> i32 {
                in_base() as i32
            }

            pub(super) fn out_ptr() -> i32 {
                out_base() as i32
            }
        }
        #[cfg(target_arch = "wasm32")]
        #[no_mangle]
        pub extern "C" fn wg_buf_ptr() -> i32 {
            __wg_windows::in_ptr()
        }
        #[cfg(target_arch = "wasm32")]
        #[no_mangle]
        pub extern "C" fn wg_buf_len() -> i32 {
            $in_len as i32
        }
        #[cfg(target_arch = "wasm32")]
        #[no_mangle]
        pub extern "C" fn wg_out_ptr() -> i32 {
            __wg_windows::out_ptr()
        }
        #[cfg(target_arch = "wasm32")]
        #[no_mangle]
        pub extern "C" fn wg_out_len() -> i32 {
            $out_len as i32
        }
        /// # Safety
        /// The host must invoke at most one ABI call per Wasm instance at a time.
        #[cfg(target_arch = "wasm32")]
        #[no_mangle]
        pub unsafe extern "C" fn on_event(
            conn_id: i64,
            phase: i32,
            flags: i32,
            ptr: i32,
            len: i32,
        ) -> i64 {
            unsafe {
                $crate::v4::invoke_window(
                    __wg_windows::in_base(),
                    $in_len,
                    __wg_windows::out_base(),
                    $out_len,
                    conn_id,
                    phase,
                    flags,
                    ptr,
                    len,
                    $handler,
                )
            }
        }
    };
}

#[cfg(test)]
mod tests {
    use super::*;

    fn input() -> [u8; 160] {
        // Independent IN fixture: absolute header offsets point into the blob
        // and the index and start-line structs are outside the arena.
        let blob = b"GET /hi HTTP/1.1\r\nHost: example\r\n\r\n";
        let mut b = [0; 160];
        let base = 72;
        put_header(&mut b, MAGIC_IN, 152, 3, base, blob.len());
        put_section(&mut b, 0, SEC_BLOB, base, blob.len(), 0);
        put_section(&mut b, 1, SEC_INDEX, 136, ENTRY_LEN, 1);
        put_section(&mut b, 2, SEC_START, 112, START_LEN, 0);
        b[base..base + blob.len()].copy_from_slice(blob);
        put32(&mut b, 112, base);
        put32(&mut b, 116, base + 4);
        put32(&mut b, 120, base + 8);
        put16(&mut b, 124, 3);
        put16(&mut b, 126, 3);
        put16(&mut b, 128, 8);
        put32(&mut b, 136, base + 18);
        put32(&mut b, 140, base + 24);
        put16(&mut b, 144, 4);
        put16(&mut b, 146, 7);
        b
    }

    #[test]
    fn reads_absolute_index_and_start_line() {
        let raw = input();
        let e = Event::parse(&raw).unwrap();
        assert_eq!(e.request_line().unwrap().target, b"/hi");
        assert_eq!(e.headers().first(b"host"), Some(&b"example"[..]));
        assert_eq!(e.state(), None);
    }

    #[test]
    fn rejects_bad_layouts() {
        for (offset, value) in [
            (4, 2u16),
            (14, 12),
            (HDR_LEN + 2, 1),
            (HDR_LEN + SEC_STRIDE, SEC_BLOB),
        ] {
            let mut raw = input();
            put16(&mut raw, offset, value);
            assert!(Event::parse(&raw).is_none());
        }
        for (offset, value) in [
            (20, 0xffff_ffff),
            (44, 137),
            (44, 112),
            (136, 18),
            (140, 152),
        ] {
            let mut raw = input();
            put32(&mut raw, offset, value);
            assert!(Event::parse(&raw).is_none());
        }
        assert!(Event::parse(&input()[..151]).is_none());
    }

    #[test]
    fn reads_conn_and_counters() {
        // blob(4) | conn(80) | counters(24), all outside a 4-byte arena.
        let mut raw = [0u8; 184];
        put_header(&mut raw, MAGIC_IN, 184, 3, 72, 4);
        put_section(&mut raw, 0, SEC_BLOB, 72, 4, 0);
        put_section(&mut raw, 1, SEC_CONN, 80, CONN_LEN, 0);
        put_section(&mut raw, 2, SEC_COUNTERS, 160, COUNTERS_LEN, 0);
        raw[72..76].copy_from_slice(b"exh2");
        put32(&mut raw, 80, 3); // flags: SNI | ALPN
        raw[84] = 4;
        put16(&mut raw, 120, 1234);
        put16(&mut raw, 122, 8080);
        put32(&mut raw, 128, 72); // SNI offset
        put32(&mut raw, 132, 2); // SNI length
        put32(&mut raw, 136, 74); // ALPN offset
        put32(&mut raw, 140, 2); // ALPN length
        put32(&mut raw, 160, 7);
        put32(&mut raw, 164, 9);
        put32(&mut raw, 168, 1);
        put32(&mut raw, 172, 2);
        put32(&mut raw, 176, 5);
        put32(&mut raw, 180, 60000);

        let event = Event::parse(&raw).unwrap();
        let conn = event.conn().unwrap();
        assert!(conn.sni_present());
        assert!(conn.alpn_present());
        assert!(!conn.upstream_known());
        assert_eq!(conn.family, 4);
        assert_eq!(conn.sni, b"ex");
        assert_eq!(conn.alpn, b"h2");
        assert_eq!(conn.remote_port, 1234);
        assert_eq!(event.payload_len(), 0);

        let counters = event.counters().unwrap();
        assert_eq!(counters.ip_window, 7);
        assert_eq!(counters.subnet_window, 9);
        assert_eq!(counters.ban_strikes, 5);
        assert_eq!(counters.window_ms, 60000);
    }

    #[test]
    fn output_preserves_explicit_empty_state() {
        let mut raw = [0; 64];
        let n = encode_output(&mut raw, Some(b"ok"), Some(&[])).unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 2);
        let state = env.sections[0];
        assert_eq!(state.kind, SEC_STATE);
        assert_eq!(env.section_bytes(state), b"");
        assert_eq!(env.section_bytes(env.sections[1]), b"ok");
        let n = encode_output(&mut raw, None, None).unwrap();
        assert_eq!(Envelope::parse(&raw[..n], MAGIC_OUT).unwrap().count, 0);
    }

    #[test]
    fn output_serializes_whole_body_replace() {
        let mut raw = [0; 96];
        let n = encode_body_replace(&mut raw, b"masked-body").unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 1);
        assert_eq!(env.sections[0].kind, SEC_BODY_REPLACE);
        assert_eq!(env.section_bytes(env.sections[0]), b"masked-body");
        assert_eq!(CAP_BODY_REPLACE, 1 << 14);
        assert_eq!(SEC_BODY_REPLACE, 11);
    }

    #[test]
    fn output_serializes_spans_after_state() {
        let spans = [(3u32, 4u32), (10u32, 2u32)];
        let mut raw = [0; 96];
        let n = encode_output_ex(
            &mut raw,
            &Effects {
                state: Some(b"st"),
                spans: Some(&spans),
                ..Effects::default()
            },
        )
        .unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 2);
        assert_eq!(env.sections[0].kind, SEC_STATE);
        assert_eq!(env.section_bytes(env.sections[0]), b"st");
        let section = env.sections[1];
        assert_eq!(section.kind, SEC_SPANS);
        assert_eq!(section.len, 16);
        let data = env.section_bytes(section);
        assert_eq!(u32_at(data, 0), Some(3));
        assert_eq!(u32_at(data, 4), Some(4));
        assert_eq!(u32_at(data, 8), Some(10));
        assert_eq!(u32_at(data, 12), Some(2));
        assert_eq!(SEC_SPANS, 9);
        assert_eq!(CAP_SPANS, 1 << 9);
    }

    #[test]
    fn output_spans_writes_only_section_nine() {
        let spans = [(2u32, 3u32)];
        let mut raw = [0; 64];
        assert!(Output { buf: &mut raw }.spans(&spans));
        // Header (24) + one entry (16) + one 8-byte record, aligned to 8.
        let env = Envelope::parse(&raw[..48], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 1);
        assert_eq!(env.sections[0].kind, SEC_SPANS);
        let data = env.section_bytes(env.sections[0]);
        assert_eq!(u32_at(data, 0), Some(2));
        assert_eq!(u32_at(data, 4), Some(3));
    }

    #[test]
    fn empty_spans_is_a_present_section() {
        let mut raw = [0; 64];
        let n = encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&[]),
                ..Effects::default()
            },
        )
        .unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 1);
        assert_eq!(env.sections[0].kind, SEC_SPANS);
        assert_eq!(env.sections[0].len, 0);
    }

    #[test]
    fn rejects_exclusive_output_effects() {
        let spans = [(0u32, 1u32)];
        let mut raw = [0; 96];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                mutation: Some(b"x"),
                spans: Some(&spans),
                ..Effects::default()
            },
        )
        .is_none());
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                body_replace: Some(b"x"),
                spans: Some(&spans),
                ..Effects::default()
            },
        )
        .is_none());
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                mutation: Some(b"x"),
                body_replace: Some(b"y"),
                ..Effects::default()
            },
        )
        .is_none());
    }

    #[test]
    fn rejects_invalid_span_records() {
        let mut raw = [0; 2048];
        let empty = [(0u32, 0u32)];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&empty),
                ..Effects::default()
            },
        )
        .is_none());
        let long = [(0u32, 1025u32)];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&long),
                ..Effects::default()
            },
        )
        .is_none());
        let too_many = [(0u32, 1u32); 129];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&too_many),
                ..Effects::default()
            },
        )
        .is_none());
        let overflow = [(u32::MAX, 2u32)];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&overflow),
                ..Effects::default()
            },
        )
        .is_none());
    }

    #[test]
    fn accepts_span_record_limits() {
        let mut raw = [0; 2048];
        let max_len = [(0u32, 1024u32)];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&max_len),
                ..Effects::default()
            },
        )
        .is_some());
        let max_count = [(0u32, 1u32); MAX_SPANS];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&max_count),
                ..Effects::default()
            },
        )
        .is_some());
    }

    #[test]
    fn header_op_constructors_name_the_operation() {
        assert_eq!(HEADER_OP_MASK, 1);
        assert_eq!(HEADER_OP_DROP, 2);
        let mask = HeaderOp::mask(7);
        assert_eq!(mask.op, HEADER_OP_MASK);
        assert_eq!(mask.index, 7);
        let drop = HeaderOp::drop(9);
        assert_eq!(drop.op, HEADER_OP_DROP);
        assert_eq!(drop.index, 9);
    }

    #[test]
    fn output_serializes_header_ops_as_kind_ten() {
        let ops = [HeaderOp::mask(2), HeaderOp::drop(7)];
        let mut raw = [0; 96];
        let n = encode_output_ex(
            &mut raw,
            &Effects {
                header_ops: Some(&ops),
                ..Effects::default()
            },
        )
        .unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 1);
        let section = env.sections[0];
        assert_eq!(section.kind, SEC_HEADER_OPS);
        assert_eq!(section.len, 8);
        let data = env.section_bytes(section);
        assert_eq!(data, &[1, 0, 2, 0, 2, 0, 7, 0]);
        assert_eq!(data[0], HEADER_OP_MASK);
        assert_eq!(u16_at(data, 2), Some(2));
        assert_eq!(data[1], 0); // reserved
        assert_eq!(data[4], HEADER_OP_DROP);
        assert_eq!(u16_at(data, 6), Some(7));
        assert_eq!(data[5], 0); // reserved
        assert_eq!(SEC_HEADER_OPS, 10);
        assert_eq!(CAP_HEADER_OPS, 1 << 10);
    }

    #[test]
    fn output_orders_header_ops_after_state() {
        let ops = [HeaderOp::mask(1)];
        let mut raw = [0; 96];
        let n = encode_output_ex(
            &mut raw,
            &Effects {
                state: Some(b"st"),
                header_ops: Some(&ops),
                ..Effects::default()
            },
        )
        .unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 2);
        assert_eq!(env.sections[0].kind, SEC_STATE);
        assert_eq!(env.section_bytes(env.sections[0]), b"st");
        assert_eq!(env.sections[1].kind, SEC_HEADER_OPS);
        assert_eq!(env.section_bytes(env.sections[1]), &[1, 0, 1, 0]);
    }

    #[test]
    fn output_header_ops_writes_only_section_ten() {
        let ops = [HeaderOp::drop(3)];
        let mut raw = [0; 64];
        assert!(Output { buf: &mut raw }.header_ops(&ops));
        // Header (24) + one entry (16) + one 4-byte record, aligned to 8.
        let env = Envelope::parse(&raw[..48], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 1);
        assert_eq!(env.sections[0].kind, SEC_HEADER_OPS);
        assert_eq!(env.section_bytes(env.sections[0]), &[2, 0, 3, 0]);
    }

    #[test]
    fn empty_header_ops_is_a_present_section() {
        let mut raw = [0; 64];
        let n = encode_output_ex(
            &mut raw,
            &Effects {
                header_ops: Some(&[]),
                ..Effects::default()
            },
        )
        .unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.count, 1);
        assert_eq!(env.sections[0].kind, SEC_HEADER_OPS);
        assert_eq!(env.sections[0].len, 0);
    }

    #[test]
    fn rejects_header_ops_combined_with_body_effects() {
        let ops = [HeaderOp::mask(0)];
        let spans = [(0u32, 1u32)];
        let mut raw = [0; 128];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                mutation: Some(b"x"),
                header_ops: Some(&ops),
                ..Effects::default()
            },
        )
        .is_none());
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                spans: Some(&spans),
                header_ops: Some(&ops),
                ..Effects::default()
            },
        )
        .is_none());
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                body_replace: Some(b"x"),
                header_ops: Some(&ops),
                ..Effects::default()
            },
        )
        .is_none());
    }

    #[test]
    fn rejects_invalid_header_ops() {
        let mut raw = [0; 2048];
        let too_many = [HeaderOp::mask(0); 129];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                header_ops: Some(&too_many),
                ..Effects::default()
            },
        )
        .is_none());
        let unknown = [HeaderOp { op: 3, index: 0 }];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                header_ops: Some(&unknown),
                ..Effects::default()
            },
        )
        .is_none());
        let mixed = [HeaderOp::mask(0), HeaderOp { op: 0, index: 1 }];
        assert!(encode_output_ex(
            &mut raw,
            &Effects {
                header_ops: Some(&mixed),
                ..Effects::default()
            },
        )
        .is_none());
    }

    #[test]
    fn accepts_header_op_limits() {
        let ops = [HeaderOp::mask(0); MAX_HEADER_OPS];
        let mut raw = [0; 1024];
        let n = encode_output_ex(
            &mut raw,
            &Effects {
                header_ops: Some(&ops),
                ..Effects::default()
            },
        )
        .unwrap();
        let env = Envelope::parse(&raw[..n], MAGIC_OUT).unwrap();
        assert_eq!(env.sections[0].len, MAX_HEADER_OPS * 4);
    }

    #[test]
    fn whole_body_is_the_complete_blob() {
        let raw = input();
        let e = Event::parse(&raw).unwrap();
        assert_eq!(e.whole_body(), e.blob());
    }

    fn overlap_input() -> [u8; 96] {
        // blob(14) | overlap(4 + 8), all inside a 28-byte arena.
        let mut raw = [0u8; 96];
        put_header(&mut raw, MAGIC_IN, 88, 2, 56, 28);
        put_section(&mut raw, 0, SEC_BLOB, 56, 14, 0);
        put_section(&mut raw, 1, SEC_OVERLAP, 72, 12, 0);
        raw[56..70].copy_from_slice(b"01234567abcdef");
        put32(&mut raw, 72, 8);
        raw[76..84].copy_from_slice(b"01234567");
        raw
    }

    #[test]
    fn reads_overlap_and_fresh_views() {
        let raw = overlap_input();
        let e = Event::parse(&raw).unwrap();
        assert_eq!(e.blob(), b"01234567abcdef");
        assert_eq!(e.overlap_len(), 8);
        assert_eq!(e.overlap(), b"01234567");
        assert_eq!(e.fresh(), b"abcdef");
        assert_eq!(SEC_OVERLAP, 7);
        assert_eq!(CAP_OVERLAP, 1 << 11);
    }

    #[test]
    fn rejects_malformed_overlap() {
        let mut raw = overlap_input();
        put32(&mut raw, 72, 9); // length above the blob
        assert!(Event::parse(&raw).is_none());

        let mut raw = overlap_input();
        put32(&mut raw, 72, 65); // length above the ABI maximum
        assert!(Event::parse(&raw).is_none());

        let mut raw = overlap_input();
        put32(&mut raw, HDR_LEN + SEC_STRIDE + 8, 11); // size does not match
        assert!(Event::parse(&raw).is_none());

        let mut raw = overlap_input();
        raw[76] ^= 0xff; // prefix differs from the blob
        assert!(Event::parse(&raw).is_none());
    }

    #[test]
    fn rejects_overlap_outside_the_arena() {
        let mut raw = overlap_input();
        put_section(&mut raw, 1, SEC_OVERLAP, 56, 12, 0); // overlaps the blob
        assert!(Event::parse(&raw).is_none());
    }
}
