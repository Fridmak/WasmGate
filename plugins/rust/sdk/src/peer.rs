//! Peer address decoded from the ABI lifecycle words.

use core::fmt;

/// The client address delivered to a lifecycle hook.
///
/// The ABI carries a 16-byte IP as two big-endian `i64` words. IPv4 is encoded
/// as the IPv4-mapped IPv6 address `::ffff:a.b.c.d`, so [`PeerAddr::from_words`]
/// parses both families and reports IPv4 through [`PeerAddr::is_ipv4`]. An
/// address with a nonzero high word is always IPv6: only the exact mapped
/// prefix is unwrapped.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum PeerAddr {
    /// An IPv4 address in network order.
    V4([u8; 4]),
    /// An IPv6 address in network order.
    V6([u8; 16]),
}

impl PeerAddr {
    /// Builds an IPv4 address from its four network-order octets.
    pub const fn from_v4(octets: [u8; 4]) -> Self {
        Self::V4(octets)
    }

    /// Builds an IPv6 address from its sixteen network-order octets.
    pub const fn from_v6(octets: [u8; 16]) -> Self {
        Self::V6(octets)
    }

    /// Decodes the two big-endian words the host passes to `on_accept` and
    /// `on_close`.
    ///
    /// A high word of zero with `0x0000ffff` in the upper half of the low word
    /// is the IPv4-mapped prefix and becomes [`PeerAddr::V4`]. Every other
    /// value, including `::` and `::1`, stays [`PeerAddr::V6`].
    pub const fn from_words(hi: i64, lo: i64) -> Self {
        let hi = hi as u64;
        let lo = lo as u64;
        if hi == 0 && lo >> 32 == 0x0000_ffff {
            return Self::V4([
                ((lo >> 24) & 0xff) as u8,
                ((lo >> 16) & 0xff) as u8,
                ((lo >> 8) & 0xff) as u8,
                (lo & 0xff) as u8,
            ]);
        }
        let mut octets = [0u8; 16];
        let mut i = 0;
        while i < 8 {
            let shift = 56 - i * 8;
            octets[i] = (hi >> shift) as u8;
            octets[i + 8] = (lo >> shift) as u8;
            i += 1;
        }
        Self::V6(octets)
    }

    /// Returns `true` for an IPv4 address, including one that arrived as the
    /// IPv4-mapped IPv6 form.
    pub const fn is_ipv4(self) -> bool {
        matches!(self, Self::V4(_))
    }

    /// Returns `true` for a native IPv6 address.
    pub const fn is_ipv6(self) -> bool {
        matches!(self, Self::V6(_))
    }

    /// Returns the four octets of an IPv4 address.
    pub const fn as_ipv4(self) -> Option<[u8; 4]> {
        match self {
            Self::V4(octets) => Some(octets),
            Self::V6(_) => None,
        }
    }

    /// Returns the sixteen octets of an IPv6 address.
    pub const fn as_ipv6(self) -> Option<[u8; 16]> {
        match self {
            Self::V4(_) => None,
            Self::V6(octets) => Some(octets),
        }
    }

    /// Returns the canonical sixteen network-order octets.
    ///
    /// An IPv4 address is returned in its IPv4-mapped form `::ffff:a.b.c.d`,
    /// which is exactly the byte sequence the host encoded.
    pub const fn octets(self) -> [u8; 16] {
        match self {
            Self::V4([a, b, c, d]) => [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, a, b, c, d],
            Self::V6(octets) => octets,
        }
    }
}

impl fmt::Display for PeerAddr {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match *self {
            Self::V4([a, b, c, d]) => write!(f, "{a}.{b}.{c}.{d}"),
            Self::V6(octets) => {
                let mut groups = [0u16; 8];
                for (i, group) in groups.iter_mut().enumerate() {
                    *group = u16::from_be_bytes([octets[i * 2], octets[i * 2 + 1]]);
                }
                let (zero_start, zero_len) = longest_zero_run(&groups);
                let compress = zero_len >= 2;
                let mut i = 0;
                while i < 8 {
                    if compress && i == zero_start {
                        f.write_str("::")?;
                        i += zero_len;
                        if i < 8 {
                            write!(f, "{:x}", groups[i])?;
                            i += 1;
                        }
                    } else {
                        if i != 0 {
                            f.write_str(":")?;
                        }
                        write!(f, "{:x}", groups[i])?;
                        i += 1;
                    }
                }
                Ok(())
            }
        }
    }
}

/// Returns the first longest run of zero groups, or `(0, 0)` when there is
/// none. RFC 5952 compresses only runs of at least two groups.
fn longest_zero_run(groups: &[u16; 8]) -> (usize, usize) {
    let mut best = (0, 0);
    let mut i = 0;
    while i < 8 {
        if groups[i] != 0 {
            i += 1;
            continue;
        }
        let start = i;
        while i < 8 && groups[i] == 0 {
            i += 1;
        }
        let len = i - start;
        if len > best.1 {
            best = (start, len);
        }
    }
    best
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::string::ToString;

    const MAPPED: u64 = 0x0000_ffff_0000_0000;

    fn v4_words(octets: [u8; 4]) -> (i64, i64) {
        let lo = MAPPED | u32::from_be_bytes(octets) as u64;
        (0, lo as i64)
    }

    #[test]
    fn decodes_ipv4_mapped_words() {
        let (hi, lo) = v4_words([192, 168, 1, 99]);
        let addr = PeerAddr::from_words(hi, lo);
        assert_eq!(addr, PeerAddr::V4([192, 168, 1, 99]));
        assert!(addr.is_ipv4());
        assert!(!addr.is_ipv6());
        assert_eq!(addr.as_ipv4(), Some([192, 168, 1, 99]));
        assert_eq!(addr.as_ipv6(), None);
        assert_eq!(
            addr.octets(),
            [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 192, 168, 1, 99]
        );
        assert_eq!(addr.to_string(), "192.168.1.99");
    }

    #[test]
    fn decodes_ipv4_boundaries() {
        let (hi, lo) = v4_words([0, 0, 0, 0]);
        assert_eq!(PeerAddr::from_words(hi, lo).to_string(), "0.0.0.0");

        let (hi, lo) = v4_words([255, 255, 255, 255]);
        let addr = PeerAddr::from_words(hi, lo);
        assert_eq!(addr, PeerAddr::V4([255, 255, 255, 255]));
        assert_eq!(addr.to_string(), "255.255.255.255");
    }

    #[test]
    fn keeps_native_ipv6() {
        let addr = PeerAddr::from_words(0x2001_0db8_0000_0000u64 as i64, 1);
        assert_eq!(
            addr,
            PeerAddr::V6([0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1])
        );
        assert!(addr.is_ipv6());
        assert_eq!(addr.as_ipv4(), None);
        assert_eq!(addr.to_string(), "2001:db8::1");
    }

    #[test]
    fn ipv6_display_uses_rfc_5952_compression() {
        let cases = [
            ([0u8; 16], "::"),
            ([0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1], "::1"),
            (
                [0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1],
                "2001:db8::1",
            ),
            (
                [0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1],
                "2001:db8::1:0:0:1",
            ),
            (
                [0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
                "2001:db8:1::",
            ),
            (
                [0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, 2, 0, 3, 0, 4, 0, 5, 0, 6],
                "2001:db8:1:2:3:4:5:6",
            ),
        ];
        for (octets, want) in cases {
            assert_eq!(PeerAddr::from_v6(octets).to_string(), want);
        }
    }

    #[test]
    fn unspecified_and_loopback_stay_ipv6() {
        assert_eq!(PeerAddr::from_words(0, 0).to_string(), "::");
        assert_eq!(PeerAddr::from_words(0, 1).to_string(), "::1");
    }
}
