//! Minimal WasmGate ABI v4 lifecycle guest on `wg-sdk`.
//!
//! `lifecycle!` exports `wg_abi`, `wg_caps` (with `CapLifecycle`), `on_accept`
//! and `on_close_ex`, and installs the panic handler. The policy serves both
//! hooks and tells them apart through [`Hook`]; replace its body with your own
//! rule. The same function runs under `cargo test` without Wasm.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::{lifecycle, Hook, LifecycleCtx, PeerAddr, Verdict};

lifecycle!(policy);

fn policy(ctx: LifecycleCtx) -> Verdict {
    match ctx.phase {
        Hook::Accept if blocked(ctx.peer) => Verdict::DENY,
        Hook::Accept | Hook::Close => Verdict::ALLOW,
    }
}

/// Example rule: reject the documentation range `192.0.2.0/24`.
fn blocked(peer: PeerAddr) -> bool {
    peer.as_ipv4()
        .is_some_and(|octets| octets[0] == 192 && octets[1] == 0 && octets[2] == 2)
}

#[cfg(test)]
mod tests {
    use super::*;
    use wg_sdk::dispatch_accept;

    const MAPPED: u64 = 0x0000_ffff_0000_0000;

    fn accept(octets: [u8; 4]) -> i32 {
        let lo = (MAPPED | u32::from_be_bytes(octets) as u64) as i64;
        dispatch_accept(0, lo, 1234, policy)
    }

    #[test]
    fn rejects_the_example_range() {
        assert_eq!(accept([192, 0, 2, 1]), 1);
        assert_eq!(accept([192, 0, 2, 255]), 1);
    }

    #[test]
    fn allows_neighbours_and_other_families() {
        assert_eq!(accept([192, 0, 3, 1]), 0);
        assert_eq!(accept([127, 0, 0, 1]), 0);
        assert_eq!(
            dispatch_accept(0x2001_0db8_0000_0000u64 as i64, 1, 1234, policy),
            0
        );
    }
}
