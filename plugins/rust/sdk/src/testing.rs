//! Native test harness.
//!
//! The same policy function that runs under Wasm runs here with a fake context:
//! no Wasm runtime, no host, no clock. The harness owns the OUT window and
//! scratch buffer, runs the policy, and decodes the effect it wrote.
//!
//! ```
//! use wg_sdk::{caps, testing, Ctx, Phase, Verdict};
//!
//! fn allow(_: &mut Ctx<'_>) -> Verdict {
//!     Verdict::ALLOW
//! }
//!
//! let mut out = [0u8; 64];
//! let mut scratch = [0u8; 64];
//! let mut test = testing::Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch);
//! test.caps = caps::HTTP_HEADERS;
//! let outcome = testing::run(test, allow);
//! assert_eq!(outcome.verdict, Verdict::ALLOW);
//! ```

use crate::ctx::{Ctx, Headers};
use crate::state::State;
use crate::verdict::{Flags, Verdict};
use wg_common::v4::{ConnInfo, Counters, Phase, RequestLine, ResponseLine};

const MAGIC_OUT: u32 = 0x5747_344f;
const HDR_LEN: usize = 24;
const ENTRY_LEN: usize = 16;
const SEC_STATE: u16 = 5;
const SEC_MUTATION: u16 = 6;
const SEC_SPANS: u16 = 9;
const SEC_HEADER_OPS: u16 = 10;
const SEC_BODY_REPLACE: u16 = 11;

/// One fake event call.
///
/// Fields default to an empty payload, no headers, no state, and no
/// capabilities. Set the fields the policy reads, then pass the value to
/// [`run`].
pub struct Test<'a> {
    /// Connection identifier, visible through [`Ctx::conn_id`].
    pub conn_id: u64,
    /// Event phase.
    pub phase: Phase,
    /// Event flags.
    pub flags: Flags,
    /// Payload body.
    pub body: &'a [u8],
    /// Already-forwarded body prefix, presented as IN section 7.
    pub overlap: &'a [u8],
    /// Header pairs, compared case-insensitively like the host index.
    pub headers: &'a [(&'a [u8], &'a [u8])],
    /// Request line for `Phase::RequestHeaders`.
    pub request_line: Option<RequestLine<'a>>,
    /// Response line for `Phase::ResponseHeaders`.
    pub response_line: Option<ResponseLine<'a>>,
    /// Raw state section.
    pub state: Option<&'a [u8]>,
    /// Connection metadata.
    pub conn: Option<ConnInfo<'a>>,
    /// Kernel rate-limit snapshot.
    pub counters: Option<Counters>,
    /// Capability bits the fake guest declares.
    pub caps: i64,
    /// OUT window the policy writes to.
    pub out: &'a mut [u8],
    /// Scratch buffer for multi-span rewrites and typed state.
    pub scratch: &'a mut [u8],
}

impl<'a> Test<'a> {
    /// Creates a test call with empty headers, no state, and no capabilities.
    pub fn new(phase: Phase, body: &'a [u8], out: &'a mut [u8], scratch: &'a mut [u8]) -> Self {
        Self {
            conn_id: 0,
            phase,
            flags: Flags::NONE,
            body,
            overlap: &[],
            headers: &[],
            request_line: None,
            response_line: None,
            state: None,
            conn: None,
            counters: None,
            caps: 0,
            out,
            scratch,
        }
    }

    /// Sets the event flags.
    pub fn with_flags(mut self, flags: Flags) -> Self {
        self.flags = flags;
        self
    }

    /// Sets the already-forwarded overlap prefix.
    pub fn with_overlap(mut self, overlap: &'a [u8]) -> Self {
        self.overlap = overlap;
        self
    }

    /// Sets the header pairs.
    pub fn with_headers(mut self, headers: &'a [(&'a [u8], &'a [u8])]) -> Self {
        self.headers = headers;
        self
    }

    /// Sets the raw state section.
    pub fn with_state(mut self, state: &'a [u8]) -> Self {
        self.state = Some(state);
        self
    }

    /// Sets the request line.
    pub fn with_request_line(mut self, line: RequestLine<'a>) -> Self {
        self.request_line = Some(line);
        self
    }

    /// Sets the capability bits.
    pub fn with_caps(mut self, caps: i64) -> Self {
        self.caps = caps;
        self
    }
}

/// What the policy returned and wrote.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Outcome<'a> {
    /// The policy verdict.
    pub verdict: Verdict,
    /// Encoded OUT envelope length, or `0` when the policy wrote nothing.
    pub written: usize,
    /// OUT section 11, the complete body replacement.
    pub body_replace: Option<&'a [u8]>,
    /// OUT section 6, the mutated chunk.
    pub mutation: Option<&'a [u8]>,
    /// OUT section 5, the new state.
    pub state: Option<&'a [u8]>,
    /// OUT section 9, the raw span records.
    ///
    /// The payload is consecutive little-endian `{off: u32, len: u32}` pairs;
    /// [`spans`] decodes them. `None` when the policy wrote no spans section.
    pub spans: Option<&'a [u8]>,
    /// OUT section 10, the raw header-op records.
    ///
    /// The payload is consecutive `{op: u8, reserved: u8, index: u16}` records
    /// with the index little-endian; [`header_ops`] decodes them. `None` when
    /// the policy wrote no header-ops section.
    pub header_ops: Option<&'a [u8]>,
}

/// Runs `policy` against `test` and decodes the effect it wrote.
///
/// The policy sees the same [`Ctx`] it sees under Wasm. The OUT window and
/// scratch buffer are borrowed from `test`; the returned [`Outcome`] borrows
/// the window, so inspect it before reusing the buffer.
pub fn run<'a, F>(test: Test<'a>, policy: F) -> Outcome<'a>
where
    F: FnOnce(&mut Ctx<'_>) -> Verdict,
{
    let Test {
        conn_id,
        phase,
        flags,
        body,
        overlap,
        headers,
        request_line,
        response_line,
        state,
        conn,
        counters,
        caps,
        out,
        scratch,
    } = test;
    let mut ctx = Ctx::from_parts(
        conn_id,
        phase,
        flags,
        body,
        overlap,
        Headers::from_pairs(headers),
        request_line,
        response_line,
        state,
        conn,
        counters,
        out,
        scratch,
        caps,
    );
    let verdict = policy(&mut ctx);
    let written = ctx.written();
    let window = ctx.into_window();
    Outcome {
        verdict,
        written,
        body_replace: section(window, written, SEC_BODY_REPLACE),
        mutation: section(window, written, SEC_MUTATION),
        state: section(window, written, SEC_STATE),
        spans: section(window, written, SEC_SPANS),
        header_ops: section(window, written, SEC_HEADER_OPS),
    }
}

/// Decodes a state value written by `policy` through a previous run.
///
/// The harness does not keep a decoded state; this helper applies the same
/// [`State`] rules the guest uses on the next event.
pub fn decode_state<T: State>(outcome: &Outcome<'_>) -> Result<T, crate::state::StateError> {
    match outcome.state {
        Some(bytes) if bytes.len() == T::LEN => T::decode(bytes),
        Some(bytes) => Err(crate::state::StateError::Size {
            expected: T::LEN,
            actual: bytes.len(),
        }),
        None => Err(crate::state::StateError::Missing),
    }
}

/// One decoded OUT section 9 record: a body range the kernel masks.
///
/// `off` counts from the start of the event body and `len` is the number of
/// bytes; masking preserves the length, so the body layout is unchanged.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Span {
    /// Byte offset from the start of the event body.
    pub off: u32,
    /// Number of bytes to mask.
    pub len: u32,
}

/// Decodes a raw OUT section 9 payload into [`Span`] records.
///
/// Use it on [`Outcome::spans`] in native tests. This is a test decoder, not a
/// production ABI path: it trusts the payload layout, reads consecutive
/// little-endian `{off: u32, len: u32}` records, and ignores a trailing partial
/// record instead of rejecting it. An absent section yields no records.
pub fn spans(raw: Option<&[u8]>) -> impl Iterator<Item = Span> + '_ {
    raw.unwrap_or(&[]).chunks_exact(8).map(|record| Span {
        off: u32::from_le_bytes([record[0], record[1], record[2], record[3]]),
        len: u32::from_le_bytes([record[4], record[5], record[6], record[7]]),
    })
}

/// Decodes a raw OUT section 10 payload into [`HeaderOp`](crate::HeaderOp)
/// records.
///
/// Use it on [`Outcome::header_ops`] in native tests. This is a test decoder,
/// not a production ABI path: it trusts the payload layout, reads consecutive
/// `{op: u8, reserved: u8, index: u16 little-endian}` records, ignores the
/// reserved byte, and drops a trailing partial record instead of rejecting it.
/// An absent section yields no records.
pub fn header_ops(raw: Option<&[u8]>) -> impl Iterator<Item = crate::HeaderOp> + '_ {
    raw.unwrap_or(&[])
        .chunks_exact(4)
        .map(|record| crate::HeaderOp {
            op: record[0],
            index: u16::from_le_bytes([record[2], record[3]]),
        })
}

fn section<'a>(window: &'a [u8], written: usize, kind: u16) -> Option<&'a [u8]> {
    let raw = window.get(..written)?;
    if raw.len() < HDR_LEN {
        return None;
    }
    if u32::from_le_bytes(raw[0..4].try_into().ok()?) != MAGIC_OUT {
        return None;
    }
    let count = u16::from_le_bytes(raw[12..14].try_into().ok()?) as usize;
    for i in 0..count {
        let offset = HDR_LEN + i * ENTRY_LEN;
        let entry = raw.get(offset..offset + ENTRY_LEN)?;
        if u16::from_le_bytes(entry[0..2].try_into().ok()?) != kind {
            continue;
        }
        let start = u32::from_le_bytes(entry[4..8].try_into().ok()?) as usize;
        let len = u32::from_le_bytes(entry[8..12].try_into().ok()?) as usize;
        return raw.get(start..start.checked_add(len)?);
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::caps;
    use crate::state::Bytes;
    use std::vec::Vec;

    fn allow(_: &mut Ctx<'_>) -> Verdict {
        Verdict::ALLOW
    }

    #[test]
    fn runs_a_policy_and_decodes_the_body_replacement() {
        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let test = Test::new(Phase::RequestBody, b"secret", &mut out, &mut scratch)
            .with_caps(caps::BODY_REPLACE);
        let outcome = run(test, |ctx| {
            ctx.out().replace_body(b"******").unwrap();
            Verdict::ALLOW
        });
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(outcome.body_replace, Some(&b"******"[..]));
        assert_eq!(outcome.written, 48);
    }

    #[test]
    fn decodes_state_written_by_the_policy() {
        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch)
            .with_caps(caps::STATE_OUT);
        let outcome = run(test, |ctx| {
            ctx.out().state(&Bytes::new([9, 8, 7, 6])).unwrap();
            Verdict::ALLOW
        });
        assert_eq!(outcome.state, Some(&[9, 8, 7, 6][..]));
        assert_eq!(
            decode_state::<Bytes<4>>(&outcome),
            Ok(Bytes::new([9, 8, 7, 6]))
        );
    }

    #[test]
    fn decodes_spans_written_by_the_policy() {
        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let test =
            Test::new(Phase::RequestBody, b"secret", &mut out, &mut scratch).with_caps(caps::SPANS);
        let outcome = run(test, |ctx| {
            // `Out::spans` takes `(start, end)` body ranges, so (2, 5) encodes
            // one record with `off = 2`, `len = 3`.
            ctx.out().spans(&[(2, 5)]).unwrap();
            Verdict::ALLOW
        });
        assert_eq!(outcome.spans, Some(&[2, 0, 0, 0, 3, 0, 0, 0][..]));
        assert_eq!(
            spans(outcome.spans).collect::<Vec<_>>(),
            [Span { off: 2, len: 3 }]
        );

        let mut quiet_out = [0u8; 8];
        let mut quiet_scratch = [0u8; 8];
        let quiet = Test::new(
            Phase::RequestBody,
            b"secret",
            &mut quiet_out,
            &mut quiet_scratch,
        )
        .with_caps(caps::SPANS);
        let untouched = run(quiet, |_| Verdict::ALLOW);
        assert_eq!(untouched.spans, None);
        assert_eq!(spans(untouched.spans).count(), 0);
    }

    #[test]
    fn decodes_header_ops_written_by_the_policy() {
        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch)
            .with_caps(caps::HEADER_OPS);
        let outcome = run(test, |ctx| {
            ctx.out()
                .header_ops(&[crate::HeaderOp::mask(2), crate::HeaderOp::drop(7)])
                .unwrap();
            Verdict::ALLOW
        });
        assert_eq!(outcome.header_ops, Some(&[1, 0, 2, 0, 2, 0, 7, 0][..]));
        assert_eq!(
            header_ops(outcome.header_ops).collect::<Vec<_>>(),
            [crate::HeaderOp::mask(2), crate::HeaderOp::drop(7)]
        );

        let mut quiet_out = [0u8; 8];
        let mut quiet_scratch = [0u8; 8];
        let quiet = Test::new(
            Phase::RequestHeaders,
            b"",
            &mut quiet_out,
            &mut quiet_scratch,
        )
        .with_caps(caps::HEADER_OPS);
        let untouched = run(quiet, |_| Verdict::ALLOW);
        assert_eq!(untouched.header_ops, None);
        assert_eq!(header_ops(untouched.header_ops).count(), 0);
    }

    #[test]
    fn deny_and_no_effect_are_reported() {
        let mut out = [0u8; 8];
        let mut scratch = [0u8; 8];
        let test = Test::new(Phase::Opaque, b"x", &mut out, &mut scratch);
        let outcome = run(test, |_| Verdict::DENY);
        assert_eq!(outcome.verdict, Verdict::DENY);
        assert_eq!(outcome.written, 0);
        assert_eq!(outcome.body_replace, None);
        assert_eq!(outcome.state, None);
    }

    #[test]
    fn policy_reads_headers_and_body() {
        let mut out = [0u8; 8];
        let mut scratch = [0u8; 8];
        let test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch)
            .with_headers(&[(b"Host", b"example.test")]);
        let outcome = run(test, |ctx| {
            if ctx.headers().first(b"host") == Some(&b"example.test"[..]) {
                Verdict::ALLOW
            } else {
                Verdict::DENY
            }
        });
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        let _ = allow;
    }
}
