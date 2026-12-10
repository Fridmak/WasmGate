//! Verdict and event flags.

/// The value an event policy returns to the host.
///
/// The ABI encodes the verdict in the low 32 bits of the `on_event` result:
/// `0` allows, `1` denies, and `2 + n` routes to `route_pools[n]`. The SDK
/// exposes all three so a policy does not need raw integers.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Verdict(i32);

impl Verdict {
    /// Allows the event and forwards it unchanged (ABI value `0`).
    pub const ALLOW: Self = Self(0);

    /// Denies the event and closes the connection (ABI value `1`).
    pub const DENY: Self = Self(1);

    /// Routes the connection to `route_pools[index]` (ABI value `2 + index`).
    ///
    /// The kernel validates the index against the listener's pool list; an
    /// out-of-range index is denied.
    pub const fn route(index: u16) -> Self {
        Self(2 + index as i32)
    }

    /// Returns the raw low-32-bit verdict the host expects.
    pub const fn code(self) -> i32 {
        self.0
    }

    /// Returns `true` for [`Verdict::ALLOW`].
    pub const fn is_allow(self) -> bool {
        self.0 == Self::ALLOW.0
    }

    /// Returns `true` for [`Verdict::DENY`].
    pub const fn is_deny(self) -> bool {
        self.0 == Self::DENY.0
    }

    /// Returns the route index when this verdict is `2 + n`.
    pub const fn route_index(self) -> Option<u16> {
        if self.0 >= 2 {
            Some((self.0 - 2) as u16)
        } else {
            None
        }
    }
}

impl From<Verdict> for i32 {
    fn from(verdict: Verdict) -> Self {
        verdict.code()
    }
}

/// Event flags from the ABI call, without the raw bit arithmetic.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Flags(u32);

impl Flags {
    /// No flags set.
    pub const NONE: Self = Self(0);
    /// The first unit of a message or stream.
    pub const FIRST: Self = Self(1);
    /// The last unit of a message or stream.
    pub const LAST: Self = Self(2);
    /// The host could not deliver the complete unit within its limits.
    pub const TRUNCATED: Self = Self(4);
    /// Client-to-server direction.
    pub const CLIENT_TO_SERVER: Self = Self(8);
    /// Server-to-client direction.
    pub const SERVER_TO_CLIENT: Self = Self(16);

    /// Builds a flag view from the raw ABI bits.
    pub const fn from_bits(bits: u32) -> Self {
        Self(bits)
    }

    /// Returns the raw ABI bits.
    pub const fn bits(self) -> u32 {
        self.0
    }

    /// Returns `true` when every bit of `other` is set.
    pub const fn contains(self, other: Self) -> bool {
        self.0 & other.0 == other.0
    }

    /// Returns `true` for the first unit of a message or stream.
    pub const fn first(self) -> bool {
        self.contains(Self::FIRST)
    }

    /// Returns `true` for the last unit of a message or stream.
    pub const fn last(self) -> bool {
        self.contains(Self::LAST)
    }

    /// Returns `true` when the host truncated the unit.
    pub const fn truncated(self) -> bool {
        self.contains(Self::TRUNCATED)
    }

    /// Returns `true` for client-to-server events.
    pub const fn client_to_server(self) -> bool {
        self.contains(Self::CLIENT_TO_SERVER)
    }

    /// Returns `true` for server-to-client events.
    pub const fn server_to_client(self) -> bool {
        self.contains(Self::SERVER_TO_CLIENT)
    }
}
