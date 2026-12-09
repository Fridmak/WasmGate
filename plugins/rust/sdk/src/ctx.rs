//! Typed event context.

use crate::out::Out;
use crate::state::{State, StateError};
use crate::verdict::Flags;
use wg_common::v4;

/// An indexed view of the event headers.
///
/// The ABI host builds the index, so the SDK never parses a header block. The
/// native test harness can supply plain `(name, value)` pairs instead.
#[derive(Clone, Copy)]
pub struct Headers<'a> {
    inner: Inner<'a>,
}

#[derive(Clone, Copy)]
enum Inner<'a> {
    Abi(v4::HeaderIndex<'a>),
    Pairs(&'a [(&'a [u8], &'a [u8])]),
}

impl<'a> Headers<'a> {
    pub(crate) const fn from_abi(index: v4::HeaderIndex<'a>) -> Self {
        Self {
            inner: Inner::Abi(index),
        }
    }

    /// Builds a header view from plain pairs, for native policy tests.
    pub const fn from_pairs(pairs: &'a [(&'a [u8], &'a [u8])]) -> Self {
        Self {
            inner: Inner::Pairs(pairs),
        }
    }

    /// An empty header view.
    pub const fn empty() -> Self {
        Self {
            inner: Inner::Pairs(&[]),
        }
    }

    /// Returns the header at index `n`.
    pub fn get(self, n: usize) -> Option<(&'a [u8], &'a [u8])> {
        match self.inner {
            Inner::Abi(index) => index.get(n),
            Inner::Pairs(pairs) => pairs.get(n).copied(),
        }
    }

    /// Returns the first value whose name matches `name`, ignoring ASCII case.
    pub fn first(self, name: &[u8]) -> Option<&'a [u8]> {
        self.iter()
            .find(|(key, _)| wg_common::eq_ci(key, name))
            .map(|(_, value)| value)
    }

    /// Counts the fields whose name matches `name`, ignoring ASCII case.
    pub fn count(self, name: &[u8]) -> usize {
        self.iter()
            .filter(|(key, _)| wg_common::eq_ci(key, name))
            .count()
    }

    /// Iterates over all headers in wire order.
    pub fn iter(self) -> HeadersIter<'a> {
        HeadersIter {
            inner: self.inner,
            pos: 0,
        }
    }
}

/// Iterator returned by [`Headers::iter`].
#[derive(Clone, Copy)]
pub struct HeadersIter<'a> {
    inner: Inner<'a>,
    pos: usize,
}

impl<'a> Iterator for HeadersIter<'a> {
    type Item = (&'a [u8], &'a [u8]);

    fn next(&mut self) -> Option<Self::Item> {
        let item = match self.inner {
            Inner::Abi(index) => index.get(self.pos)?,
            Inner::Pairs(pairs) => *pairs.get(self.pos)?,
        };
        self.pos += 1;
        Some(item)
    }
}

/// One body event as two views: the already-inspected overlap prefix and the
/// fresh bytes the proxy will forward after an allow verdict.
///
/// The host presents both views as one contiguous blob. This type keeps the
/// boundary explicit without making a policy compute `blob[overlap_len..]`
/// itself. `find` and `find_ci` search across the boundary.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Payload<'a> {
    overlap: &'a [u8],
    fresh: &'a [u8],
}

impl<'a> Payload<'a> {
    /// Builds a payload view from its two parts.
    pub const fn new(overlap: &'a [u8], fresh: &'a [u8]) -> Self {
        Self { overlap, fresh }
    }

    /// An empty payload.
    pub const fn empty() -> Self {
        Self::new(&[], &[])
    }

    /// Returns the already-forwarded prefix.
    pub const fn overlap(self) -> &'a [u8] {
        self.overlap
    }

    /// Returns the fresh bytes of the event.
    pub const fn fresh(self) -> &'a [u8] {
        self.fresh
    }

    /// Returns the number of overlap bytes.
    pub const fn overlap_len(self) -> usize {
        self.overlap.len()
    }

    /// Returns the combined length of overlap and fresh.
    pub const fn len(self) -> usize {
        self.overlap.len() + self.fresh.len()
    }

    /// Returns `true` when both parts are empty.
    pub const fn is_empty(self) -> bool {
        self.overlap.is_empty() && self.fresh.is_empty()
    }

    /// Returns the byte at combined offset `index`, or `None` past the end.
    pub fn byte(self, index: usize) -> Option<u8> {
        if index < self.overlap.len() {
            self.overlap.get(index).copied()
        } else {
            self.fresh.get(index - self.overlap.len()).copied()
        }
    }

    /// Returns the first exact occurrence of `needle`, including a match that
    /// starts in overlap and ends in fresh.
    pub fn find(self, needle: &[u8]) -> Option<usize> {
        self.find_with(needle, |a, b| a == b)
    }

    /// Returns the first ASCII case-insensitive occurrence of `needle`.
    pub fn find_ci(self, needle: &[u8]) -> Option<usize> {
        self.find_ci_from(needle, 0)
    }

    /// Returns the first ASCII case-insensitive occurrence at or after `from`.
    pub fn find_ci_from(self, needle: &[u8], from: usize) -> Option<usize> {
        if from > self.len() {
            return None;
        }
        self.find_with_from(needle, from, wg_common::eq_ci)
    }

    /// Returns `true` when `needle` occurs in the combined payload.
    pub fn contains(self, needle: &[u8]) -> bool {
        self.find(needle).is_some()
    }

    fn find_with(self, needle: &[u8], equal: fn(&[u8], &[u8]) -> bool) -> Option<usize> {
        self.find_with_from(needle, 0, equal)
    }

    fn find_with_from(
        self,
        needle: &[u8],
        from: usize,
        equal: fn(&[u8], &[u8]) -> bool,
    ) -> Option<usize> {
        if needle.is_empty() {
            return Some(from);
        }
        let Some(end) = self.len().checked_sub(needle.len()) else {
            return None;
        };
        let mut start = from;
        while start <= end {
            let mut matched = true;
            for (i, expected) in needle.iter().enumerate() {
                let Some(actual) = self.byte(start + i) else {
                    matched = false;
                    break;
                };
                let actual = [actual];
                let expected = [*expected];
                if !equal(&actual, &expected) {
                    matched = false;
                    break;
                }
            }
            if matched {
                return Some(start);
            }
            start += 1;
        }
        None
    }
}

/// One event call: phase, flags, payload views, and the effect writer.
///
/// `Ctx` borrows the IN event for the call and the OUT window for the effect.
/// The host serializes calls per instance, so the same static scratch buffer is
/// reused between calls.
pub struct Ctx<'a> {
    conn_id: u64,
    phase: v4::Phase,
    flags: Flags,
    body: &'a [u8],
    overlap: &'a [u8],
    headers: Headers<'a>,
    request_line: Option<v4::RequestLine<'a>>,
    response_line: Option<v4::ResponseLine<'a>>,
    state: Option<&'a [u8]>,
    conn: Option<v4::ConnInfo<'a>>,
    counters: Option<v4::Counters>,
    window: &'a mut [u8],
    scratch: &'a mut [u8],
    caps: i64,
    written: usize,
}

impl<'a> Ctx<'a> {
    pub(crate) fn from_event(
        call: v4::Call,
        event: v4::Event<'a>,
        window: &'a mut [u8],
        scratch: &'a mut [u8],
        caps: i64,
    ) -> Self {
        Self {
            conn_id: call.conn_id,
            phase: call.phase,
            flags: Flags::from_bits(call.flags.bits()),
            body: event.fresh(),
            overlap: event.overlap(),
            headers: Headers::from_abi(event.headers()),
            request_line: event.request_line(),
            response_line: event.response_line(),
            state: event.state(),
            conn: event.conn(),
            counters: event.counters(),
            window,
            scratch,
            caps,
            written: 0,
        }
    }

    #[cfg(not(target_arch = "wasm32"))]
    pub(crate) fn from_parts(
        conn_id: u64,
        phase: v4::Phase,
        flags: Flags,
        body: &'a [u8],
        overlap: &'a [u8],
        headers: Headers<'a>,
        request_line: Option<v4::RequestLine<'a>>,
        response_line: Option<v4::ResponseLine<'a>>,
        state: Option<&'a [u8]>,
        conn: Option<v4::ConnInfo<'a>>,
        counters: Option<v4::Counters>,
        window: &'a mut [u8],
        scratch: &'a mut [u8],
        caps: i64,
    ) -> Self {
        Self {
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
            window,
            scratch,
            caps,
            written: 0,
        }
    }

    /// Returns the connection identifier.
    pub const fn conn_id(&self) -> u64 {
        self.conn_id
    }

    /// Returns the event phase.
    ///
    /// Match it exhaustively: the enum comes from the ABI crate, so a new ABI
    /// phase makes every policy match fail to compile.
    pub const fn phase(&self) -> v4::Phase {
        self.phase
    }

    /// Returns the event flags.
    pub const fn flags(&self) -> Flags {
        self.flags
    }

    /// Returns the complete body of a buffered body event.
    ///
    /// For a non-buffered body event this is the current chunk, and for a head
    /// or opaque event it is the payload blob. The host sends exactly one
    /// `First | Last` event per message under `body_mode: buffered`.
    pub const fn body(&self) -> &'a [u8] {
        self.body
    }

    /// Returns the already-forwarded overlap prefix of a body event.
    ///
    /// The kernel keeps the last `overlap_bytes` fresh bytes of a direction
    /// and prepends them to the next body event. The prefix was forwarded once;
    /// it is presented again so a policy can match across the unit boundary.
    /// It is empty for head events and for the first body unit of a message.
    pub const fn overlap(&self) -> &'a [u8] {
        self.overlap
    }

    /// Returns the number of already-forwarded bytes in the overlap prefix.
    pub const fn overlap_len(&self) -> usize {
        self.overlap.len()
    }

    /// Returns the fresh bytes of the event, excluding the overlap prefix.
    ///
    /// This is what the proxy forwards after an allow verdict. [`Ctx::body`]
    /// is the same view, kept under its pre-overlap name for compatibility.
    pub const fn fresh(&self) -> &'a [u8] {
        self.body
    }

    /// Returns the overlap and fresh views as one logical payload.
    ///
    /// Use [`Payload::find`] or [`Payload::contains`] to search across the
    /// boundary.
    pub const fn payload(&self) -> Payload<'a> {
        Payload::new(self.overlap, self.body)
    }

    /// Returns the indexed headers.
    pub const fn headers(&self) -> Headers<'a> {
        self.headers
    }

    /// Returns the request line on `Phase::RequestHeaders`.
    pub const fn request_line(&self) -> Option<v4::RequestLine<'a>> {
        self.request_line
    }

    /// Returns the response line on `Phase::ResponseHeaders`.
    pub const fn response_line(&self) -> Option<v4::ResponseLine<'a>> {
        self.response_line
    }

    /// Returns the raw state section.
    ///
    /// `None` means the host sent no state; `Some(&[])` is a present, empty
    /// state.
    pub const fn state_bytes(&self) -> Option<&'a [u8]> {
        self.state
    }

    /// Decodes the state section as `T`.
    ///
    /// Returns [`StateError::Missing`] when the event has no state section and
    /// [`StateError::Size`] when its length differs from [`State::LEN`].
    pub fn state<T: State>(&self) -> Result<T, StateError> {
        let bytes = self.state.ok_or(StateError::Missing)?;
        if bytes.len() != T::LEN {
            return Err(StateError::Size {
                expected: T::LEN,
                actual: bytes.len(),
            });
        }
        T::decode(bytes)
    }

    /// Returns connection metadata on pre-dial events.
    pub const fn conn(&self) -> Option<v4::ConnInfo<'a>> {
        self.conn
    }

    /// Returns the kernel rate-limit snapshot on pre-dial events.
    pub const fn counters(&self) -> Option<v4::Counters> {
        self.counters
    }

    /// Returns the effect writer for this call.
    ///
    /// The writer borrows `self` mutably, so read the body and headers before
    /// creating it. The body reference itself is independent of that borrow.
    pub fn out(&mut self) -> Out<'_> {
        Out::new(
            self.body,
            &mut *self.window,
            &mut *self.scratch,
            self.caps,
            &mut self.written,
        )
    }

    /// Returns the encoded length of the last successful effect, or `0`.
    ///
    /// The native test harness uses it to report what the policy wrote.
    pub const fn written(&self) -> usize {
        self.written
    }

    /// Returns the OUT window after the call.
    ///
    /// The native test harness uses it to decode the effect the policy wrote.
    #[cfg(not(target_arch = "wasm32"))]
    pub(crate) fn into_window(self) -> &'a [u8] {
        self.window
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::state::Bytes;

    fn ctx<'a>(state: Option<&'a [u8]>, window: &'a mut [u8], scratch: &'a mut [u8]) -> Ctx<'a> {
        Ctx::from_parts(
            7,
            v4::Phase::RequestHeaders,
            Flags::FIRST,
            b"body",
            &[],
            Headers::from_pairs(&[(b"Host", b"example.test")]),
            Some(v4::RequestLine {
                method: b"GET",
                target: b"/",
                version: b"HTTP/1.1",
            }),
            None,
            state,
            None,
            None,
            window,
            scratch,
            0,
        )
    }

    #[test]
    fn reads_headers_and_request_line() {
        let mut window = [0u8; 8];
        let mut scratch = [0u8; 8];
        let call = ctx(None, &mut window, &mut scratch);
        assert_eq!(call.conn_id(), 7);
        assert_eq!(call.headers().first(b"host"), Some(&b"example.test"[..]));
        assert_eq!(call.request_line().unwrap().target, b"/");
        assert!(call.flags().first());
    }

    #[test]
    fn typed_state_reports_missing_and_size() {
        let mut window = [0u8; 8];
        let mut scratch = [0u8; 8];
        let call = ctx(None, &mut window, &mut scratch);
        assert_eq!(call.state::<Bytes<4>>(), Err(StateError::Missing));

        let mut window = [0u8; 8];
        let mut scratch = [0u8; 8];
        let call = ctx(Some(&[1, 2]), &mut window, &mut scratch);
        assert_eq!(
            call.state::<Bytes<4>>(),
            Err(StateError::Size {
                expected: 4,
                actual: 2
            })
        );

        let mut window = [0u8; 8];
        let mut scratch = [0u8; 8];
        let call = ctx(Some(&[1, 2, 3, 4]), &mut window, &mut scratch);
        assert_eq!(call.state::<Bytes<4>>().unwrap(), Bytes::new([1, 2, 3, 4]));
    }

    #[test]
    fn payload_finds_across_the_overlap_boundary() {
        let payload = Payload::new(b"pass", b"word");
        assert_eq!(payload.len(), 8);
        assert_eq!(payload.overlap_len(), 4);
        assert_eq!(payload.byte(3), Some(b's'));
        assert_eq!(payload.byte(4), Some(b'w'));
        assert_eq!(payload.find(b"password"), Some(0));
        assert_eq!(payload.find(b"sswo"), Some(2));
        assert_eq!(payload.find(b"Password"), None);
        assert_eq!(payload.find_ci(b"Password"), Some(0));
        assert!(payload.contains(b"sw"));
        assert!(!payload.contains(b"pw"));
        assert_eq!(Payload::empty().find(b"x"), None);
    }

    #[test]
    fn ctx_exposes_overlap_and_fresh() {
        let mut window = [0u8; 8];
        let mut scratch = [0u8; 8];
        let call = Ctx::from_parts(
            7,
            v4::Phase::RequestBody,
            Flags::LAST,
            b"def",
            b"abc",
            Headers::empty(),
            None,
            None,
            None,
            None,
            None,
            &mut window,
            &mut scratch,
            0,
        );
        assert_eq!(call.overlap(), b"abc");
        assert_eq!(call.overlap_len(), 3);
        assert_eq!(call.fresh(), b"def");
        assert_eq!(call.body(), b"def");
        assert_eq!(call.payload().find(b"cde"), Some(2));
    }
}
