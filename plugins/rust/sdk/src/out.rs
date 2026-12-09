//! Effect writer over the ABI OUT envelope.
//!
//! Each method maps to one existing OUT section and one capability bit:
//!
//! | Method | OUT section | Capability | Listener requirement |
//! |---|---|---|---|
//! | [`Out::state`] | 5 state | `CapStateOut` | state enabled |
//! | [`Out::replace_same_len`] | 6 mutation | `CapMutation` | `mutation_policy: replace` |
//! | [`Out::replace`], [`Out::replace_body`], [`Out::rewrite_body`] | 11 body replace | `CapBodyReplace` | `body_mode: buffered` |
//!
//! A call rewrites the whole OUT window, so the last successful effect wins.
//! The ABI allows state and mutation in one envelope, but no current policy
//! needs both; the SDK keeps one effect per call instead of inventing a
//! combined section.

use core::ops::Range;

use crate::caps;
use crate::state::{State, StateError};
use crate::verdict::Verdict;
use wg_common::v4;

/// A failed effect write.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum OutError {
    /// The policy did not declare the capability the method requires.
    MissingCap(i64),
    /// The requested span is not inside the event body.
    SpanOutOfRange {
        /// Requested start offset.
        start: usize,
        /// Requested end offset.
        end: usize,
        /// Body length.
        len: usize,
    },
    /// A same-length replacement changed the length.
    LengthMismatch {
        /// Span length.
        expected: usize,
        /// Replacement length.
        got: usize,
    },
    /// The scratch buffer is too small for the intermediate body.
    ScratchTooSmall {
        /// Required scratch bytes.
        needed: usize,
        /// Available scratch bytes.
        capacity: usize,
    },
    /// The OUT window is too small for the encoded envelope.
    WindowTooSmall {
        /// Required OUT bytes.
        needed: usize,
        /// Available OUT bytes.
        capacity: usize,
    },
    /// The policy callback rejected the body.
    Rejected,
    /// A typed state value failed to encode.
    State(StateError),
}

/// Writes one ABI effect per call and returns a [`Verdict`].
///
/// `Out` borrows the event body, the OUT window, and a scratch buffer sized by
/// the [`plugin!`](crate::plugin) macro. The scratch is used for multi-span
/// rewrites and typed state; it is never allocated.
pub struct Out<'a> {
    body: &'a [u8],
    window: &'a mut [u8],
    scratch: &'a mut [u8],
    caps: i64,
    written: &'a mut usize,
}

impl<'a> Out<'a> {
    pub(crate) fn new(
        body: &'a [u8],
        window: &'a mut [u8],
        scratch: &'a mut [u8],
        caps: i64,
        written: &'a mut usize,
    ) -> Self {
        Self {
            body,
            window,
            scratch,
            caps,
            written,
        }
    }

    /// Returns the encoded length of the last successful effect, or `0`.
    pub fn written(&self) -> usize {
        *self.written
    }

    /// Returns the event body this writer rewrites.
    pub const fn body(&self) -> &'a [u8] {
        self.body
    }

    /// Writes a typed state value through OUT section 5.
    ///
    /// Requires `CapStateOut`. The value is encoded into the scratch buffer,
    /// then the state section is written. Returns [`OutError::State`] when
    /// encoding fails and [`OutError::ScratchTooSmall`] when the scratch cannot
    /// hold [`State::LEN`] bytes.
    pub fn state<T: State>(&mut self, state: &T) -> Result<(), OutError> {
        self.require(caps::STATE_OUT)?;
        let len = T::LEN;
        if len > self.scratch.len() {
            return Err(OutError::ScratchTooSmall {
                needed: len,
                capacity: self.scratch.len(),
            });
        }
        state
            .encode(&mut self.scratch[..len])
            .map_err(OutError::State)?;
        let total = v4::encode_output(&mut *self.window, None, Some(&self.scratch[..len])).ok_or(
            OutError::WindowTooSmall {
                needed: encoded_len(len),
                capacity: self.window.len(),
            },
        )?;
        *self.written = total;
        Ok(())
    }

    /// Writes raw state bytes through OUT section 5.
    ///
    /// Requires `CapStateOut`. An empty slice is a present, empty state
    /// section; `None` is not expressible, because a policy that does not call
    /// this method keeps the previous state.
    pub fn state_bytes(&mut self, state: &[u8]) -> Result<(), OutError> {
        self.require(caps::STATE_OUT)?;
        self.emit_state(state)
    }

    /// Replaces the complete body through OUT section 11.
    ///
    /// Requires `CapBodyReplace` and a listener with `body_mode: buffered`.
    /// The replacement may differ in length; the kernel recomputes
    /// `Content-Length`. The bytes are copied from the caller, not from the
    /// scratch buffer.
    pub fn replace_body(&mut self, body: &[u8]) -> Result<(), OutError> {
        self.require(caps::BODY_REPLACE)?;
        let total =
            v4::encode_body_replace(&mut *self.window, body).ok_or(OutError::WindowTooSmall {
                needed: encoded_len(body.len()),
                capacity: self.window.len(),
            })?;
        *self.written = total;
        Ok(())
    }

    /// Replaces one span of the body through OUT section 11.
    ///
    /// Requires `CapBodyReplace` and a buffered listener. `span` is a range in
    /// [`Out::body`]; `bytes` may have a different length. The result is built
    /// in the scratch buffer, so `span` and the replacement must fit it.
    pub fn replace(&mut self, span: Range<usize>, bytes: &[u8]) -> Result<(), OutError> {
        self.require(caps::BODY_REPLACE)?;
        let (start, end) = (span.start, span.end);
        if start > end || end > self.body.len() {
            return Err(OutError::SpanOutOfRange {
                start,
                end,
                len: self.body.len(),
            });
        }
        let new_len = self
            .body
            .len()
            .checked_sub(end - start)
            .and_then(|len| len.checked_add(bytes.len()))
            .ok_or(OutError::ScratchTooSmall {
                needed: usize::MAX,
                capacity: self.scratch.len(),
            })?;
        if new_len > self.scratch.len() {
            return Err(OutError::ScratchTooSmall {
                needed: new_len,
                capacity: self.scratch.len(),
            });
        }
        let scratch = &mut *self.scratch;
        scratch[..start].copy_from_slice(&self.body[..start]);
        scratch[start..start + bytes.len()].copy_from_slice(bytes);
        scratch[start + bytes.len()..new_len].copy_from_slice(&self.body[end..]);
        self.emit_body(new_len)
    }

    /// Replaces one span with bytes of the same length through OUT section 6.
    ///
    /// Requires `CapMutation` and a listener with `mutation_policy: replace`.
    /// The ABI mutation section carries the complete chunk, so the SDK copies
    /// the body into scratch, applies the span, and writes the whole chunk.
    /// Returns [`OutError::LengthMismatch`] when `bytes.len() != span.len()`.
    pub fn replace_same_len(&mut self, span: Range<usize>, bytes: &[u8]) -> Result<(), OutError> {
        self.require(caps::MUTATION)?;
        let (start, end) = (span.start, span.end);
        if start > end || end > self.body.len() {
            return Err(OutError::SpanOutOfRange {
                start,
                end,
                len: self.body.len(),
            });
        }
        if bytes.len() != end - start {
            return Err(OutError::LengthMismatch {
                expected: end - start,
                got: bytes.len(),
            });
        }
        if self.body.len() > self.scratch.len() {
            return Err(OutError::ScratchTooSmall {
                needed: self.body.len(),
                capacity: self.scratch.len(),
            });
        }
        let scratch = &mut *self.scratch;
        scratch[..self.body.len()].copy_from_slice(self.body);
        scratch[start..end].copy_from_slice(bytes);
        let total = v4::encode_output(&mut *self.window, Some(&scratch[..self.body.len()]), None)
            .ok_or(OutError::WindowTooSmall {
            needed: encoded_len(self.body.len()),
            capacity: self.window.len(),
        })?;
        *self.written = total;
        Ok(())
    }

    /// Builds a complete replacement body with a callback.
    ///
    /// Requires `CapBodyReplace` and a buffered listener. The callback gets the
    /// original body and the scratch buffer, and returns the replacement
    /// length. Returning `None` is [`OutError::Rejected`] and writes nothing.
    /// This is the primitive for masking: the source and destination are
    /// distinct slices, so a policy can scan and rewrite without aliasing.
    pub fn rewrite_body<F>(&mut self, rewrite: F) -> Result<(), OutError>
    where
        F: FnOnce(&[u8], &mut [u8]) -> Option<usize>,
    {
        self.require(caps::BODY_REPLACE)?;
        let Some(len) = rewrite(self.body, &mut *self.scratch) else {
            return Err(OutError::Rejected);
        };
        if len > self.scratch.len() {
            return Err(OutError::ScratchTooSmall {
                needed: len,
                capacity: self.scratch.len(),
            });
        }
        self.emit_body(len)
    }

    /// Returns [`Verdict::ALLOW`] and consumes the writer.
    pub const fn allow(self) -> Verdict {
        Verdict::ALLOW
    }

    /// Returns [`Verdict::DENY`] and consumes the writer.
    pub const fn deny(self) -> Verdict {
        Verdict::DENY
    }

    fn require(&self, cap: i64) -> Result<(), OutError> {
        if self.caps & cap == cap {
            Ok(())
        } else {
            Err(OutError::MissingCap(cap))
        }
    }

    fn emit_state(&mut self, state: &[u8]) -> Result<(), OutError> {
        let total = v4::encode_output(&mut *self.window, None, Some(state)).ok_or(
            OutError::WindowTooSmall {
                needed: encoded_len(state.len()),
                capacity: self.window.len(),
            },
        )?;
        *self.written = total;
        Ok(())
    }

    fn emit_body(&mut self, len: usize) -> Result<(), OutError> {
        let total = v4::encode_body_replace(&mut *self.window, &self.scratch[..len]).ok_or(
            OutError::WindowTooSmall {
                needed: encoded_len(len),
                capacity: self.window.len(),
            },
        )?;
        *self.written = total;
        Ok(())
    }
}

/// Encoded size of a one-effect OUT envelope carrying `len` payload bytes:
/// a 24-byte header, one 16-byte section entry, the payload at offset 40, and
/// 8-byte total alignment.
const fn encoded_len(len: usize) -> usize {
    (40 + len + 7) & !7
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::state::Bytes;

    fn writer<'a>(
        body: &'a [u8],
        window: &'a mut [u8],
        scratch: &'a mut [u8],
        caps: i64,
        written: &'a mut usize,
    ) -> Out<'a> {
        Out::new(body, window, scratch, caps, written)
    }

    #[test]
    fn replace_body_reports_the_encoded_length() {
        let mut window = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut written = 0;
        let mut out = writer(
            b"abc",
            &mut window,
            &mut scratch,
            caps::BODY_REPLACE,
            &mut written,
        );
        out.replace_body(b"xy").unwrap();
        let reported = out.written();
        drop(out);
        assert_eq!(written, encoded_len(2));
        assert_eq!(reported, encoded_len(2));
    }

    #[test]
    fn missing_capability_is_explicit() {
        let mut window = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut written = 0;
        let mut out = writer(b"abc", &mut window, &mut scratch, caps::NONE, &mut written);
        assert_eq!(
            out.replace_body(b"xy"),
            Err(OutError::MissingCap(caps::BODY_REPLACE))
        );
        drop(out);
        assert_eq!(written, 0);
    }

    #[test]
    fn replace_splices_and_checks_bounds() {
        let mut window = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut written = 0;
        let mut out = writer(
            b"abcdef",
            &mut window,
            &mut scratch,
            caps::BODY_REPLACE,
            &mut written,
        );
        out.replace(2..4, b"XYZ").unwrap();
        let reported = out.written();
        assert_eq!(
            out.replace(5..7, b"q"),
            Err(OutError::SpanOutOfRange {
                start: 5,
                end: 7,
                len: 6
            })
        );
        drop(out);
        assert_eq!(written, reported);
        // Section 11 starts at offset 40 and carries the replacement body.
        assert_eq!(&window[40..47], b"abXYZef");
    }

    #[test]
    fn same_length_replacement_uses_the_mutation_section() {
        let mut window = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut written = 0;
        let mut out = writer(
            b"abcdef",
            &mut window,
            &mut scratch,
            caps::MUTATION,
            &mut written,
        );
        out.replace_same_len(1..3, b"XY").unwrap();
        assert_eq!(
            out.replace_same_len(1..3, b"X"),
            Err(OutError::LengthMismatch {
                expected: 2,
                got: 1
            })
        );
        drop(out);
        assert_eq!(&window[40..46], b"aXYdef");
        assert_eq!(written, encoded_len(6));
    }

    #[test]
    fn typed_state_round_trips_through_the_scratch() {
        let mut window = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut written = 0;
        let mut out = writer(
            b"",
            &mut window,
            &mut scratch,
            caps::STATE_OUT,
            &mut written,
        );
        out.state(&Bytes::new([1, 2, 3, 4])).unwrap();
        drop(out);
        assert_eq!(&window[40..44], &[1, 2, 3, 4]);
        assert_eq!(written, encoded_len(4));
    }

    #[test]
    fn rewrite_body_rejects_without_writing() {
        let mut window = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut written = 0;
        let mut out = writer(
            b"abc",
            &mut window,
            &mut scratch,
            caps::BODY_REPLACE,
            &mut written,
        );
        assert_eq!(out.rewrite_body(|_, _| None), Err(OutError::Rejected));
        drop(out);
        assert_eq!(written, 0);
    }
}
