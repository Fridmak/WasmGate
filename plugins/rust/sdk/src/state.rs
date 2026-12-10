//! Fixed-size typed state.
//!
//! The ABI state slot is a byte string bounded by the kernel's state ceiling.
//! [`State`] maps it to a value type without an allocator: the implementation
//! declares its encoded length, decodes a slice of exactly that length, and
//! encodes into a caller-provided slice. [`Bytes`] is the raw fixed-size
//! implementation for policies that do not need a custom type.

/// A fixed-size value stored in the ABI state slot.
///
/// Implementations must be deterministic and total: [`State::decode`] rejects
/// any input whose length is not [`State::LEN`] or whose bytes are invalid, and
/// [`State::encode`] writes exactly [`State::LEN`] bytes.
pub trait State: Sized {
    /// Encoded length in bytes. It must be constant for the type.
    const LEN: usize;

    /// Decodes a value from exactly [`State::LEN`] bytes.
    ///
    /// Returns [`StateError::Size`] when `bytes.len() != Self::LEN` and
    /// [`StateError::Invalid`] when the bytes do not form a valid value.
    fn decode(bytes: &[u8]) -> Result<Self, StateError>;

    /// Encodes the value into `dst`, which must hold at least [`State::LEN`]
    /// bytes.
    ///
    /// Returns [`StateError::Overflow`] when `dst` is shorter than
    /// [`State::LEN`].
    fn encode(&self, dst: &mut [u8]) -> Result<(), StateError>;
}

/// A state decoding or encoding failure.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum StateError {
    /// The event carried no state section.
    Missing,
    /// The state section or destination had a different length.
    Size {
        /// The length the type requires.
        expected: usize,
        /// The length that was supplied.
        actual: usize,
    },
    /// The destination buffer is too short for the encoded value.
    Overflow {
        /// The number of bytes required.
        needed: usize,
        /// The number of bytes available.
        capacity: usize,
    },
    /// The bytes do not form a valid value for the type.
    Invalid,
}

/// A raw fixed-size byte array that implements [`State`].
///
/// It is the smallest useful state type: `Bytes<8>` stores eight opaque bytes
/// and rejects any other length.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Bytes<const N: usize>(pub [u8; N]);

impl<const N: usize> Bytes<N> {
    /// Wraps a byte array.
    pub const fn new(bytes: [u8; N]) -> Self {
        Self(bytes)
    }

    /// Returns the underlying array.
    pub const fn into_inner(self) -> [u8; N] {
        self.0
    }
}

impl<const N: usize> Default for Bytes<N> {
    fn default() -> Self {
        Self([0; N])
    }
}

impl<const N: usize> State for Bytes<N> {
    const LEN: usize = N;

    fn decode(bytes: &[u8]) -> Result<Self, StateError> {
        let src: &[u8; N] = bytes.try_into().map_err(|_| StateError::Size {
            expected: N,
            actual: bytes.len(),
        })?;
        Ok(Self(*src))
    }

    fn encode(&self, dst: &mut [u8]) -> Result<(), StateError> {
        let capacity = dst.len();
        let dst = dst.get_mut(..N).ok_or(StateError::Overflow {
            needed: N,
            capacity,
        })?;
        dst.copy_from_slice(&self.0);
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn round_trips_fixed_size_bytes() {
        let value = Bytes::new([1, 2, 3, 4]);
        let mut dst = [0u8; 4];
        value.encode(&mut dst).unwrap();
        assert_eq!(Bytes::<4>::decode(&dst).unwrap(), value);
    }

    #[test]
    fn rejects_wrong_lengths_and_short_destinations() {
        assert_eq!(
            Bytes::<4>::decode(&[1, 2, 3]),
            Err(StateError::Size {
                expected: 4,
                actual: 3
            })
        );
        assert_eq!(
            Bytes::<4>::new([1, 2, 3, 4]).encode(&mut [0u8; 2]),
            Err(StateError::Overflow {
                needed: 4,
                capacity: 2
            })
        );
    }
}
