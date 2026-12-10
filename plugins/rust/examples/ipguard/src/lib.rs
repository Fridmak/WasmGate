// Example WasmGate lifecycle plugin in Rust (#![no_std], built on `wg-sdk`).
//
// The guest denies any IPv4 peer whose last octet is 99 and allows everything
// else; on_close only observes the final counters.
//
// Build:
//   rustup target add wasm32-unknown-unknown
//   cargo build --release --target wasm32-unknown-unknown
//   cp target/wasm32-unknown-unknown/release/ipguard.wasm ./ipguard.wasm
#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::{lifecycle, Hook, LifecycleCtx, Verdict};

lifecycle!(policy);

/// Allows every connection except an IPv4 peer whose last octet is `99`.
///
/// `on_accept` receives `::ffff:a.b.c.d` for IPv4, and [`wg_sdk::PeerAddr`]
/// unwraps the mapped form before the check. Native IPv6 peers are allowed.
fn policy(ctx: LifecycleCtx) -> Verdict {
    match ctx.phase {
        Hook::Accept if blocked(ctx.peer) => Verdict::DENY,
        Hook::Accept | Hook::Close => Verdict::ALLOW,
    }
}

/// Returns `true` for an IPv4 address in the `x.x.x.99` form.
fn blocked(peer: wg_sdk::PeerAddr) -> bool {
    peer.as_ipv4().is_some_and(|octets| octets[3] == 99)
}

#[cfg(test)]
mod tests {
    use super::*;
    use wg_sdk::{dispatch_accept, dispatch_close};

    const MAPPED: u64 = 0x0000_ffff_0000_0000;

    /// Encodes an IPv4 address the way the host does for a lifecycle hook.
    fn words(octets: [u8; 4]) -> (i64, i64) {
        (0, (MAPPED | u32::from_be_bytes(octets) as u64) as i64)
    }

    fn accept(octets: [u8; 4]) -> i32 {
        let (hi, lo) = words(octets);
        dispatch_accept(hi, lo, 1234, policy)
    }

    #[test]
    fn allows_an_ordinary_ipv4_peer() {
        assert_eq!(accept([127, 0, 0, 1]), 0);
        assert_eq!(accept([10, 0, 0, 7]), 0);
    }

    #[test]
    fn denies_the_blocked_last_octet() {
        assert_eq!(accept([127, 0, 0, 99]), 1);
        assert_eq!(accept([10, 20, 30, 99]), 1);
    }

    #[test]
    fn boundaries_of_the_blocked_range_are_allowed() {
        assert_eq!(accept([127, 0, 0, 0]), 0);
        assert_eq!(accept([127, 0, 0, 98]), 0);
        assert_eq!(accept([127, 0, 0, 100]), 0);
        assert_eq!(accept([127, 0, 0, 255]), 0);
    }

    #[test]
    fn native_ipv6_is_allowed() {
        // 2001:db8::99 has a nonzero high word, so it is not IPv4-mapped and
        // the last octet rule does not apply.
        let hi = 0x2001_0db8_0000_0000u64 as i64;
        let lo = 0x0000_0000_0000_0099u64 as i64;
        assert_eq!(dispatch_accept(hi, lo, 1234, policy), 0);
    }

    #[test]
    fn close_reports_conn_id_and_counters() {
        let (hi, lo) = words([127, 0, 0, 99]);
        let mut seen = None;
        dispatch_close(9, hi, lo, 100, 200, |ctx| {
            seen = Some((ctx.conn_id, ctx.rx_bytes, ctx.tx_bytes, ctx.phase));
            policy(ctx)
        });
        assert_eq!(seen, Some((9, 100, 200, Hook::Close)));
    }
}
