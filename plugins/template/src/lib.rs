//! Minimal WasmGate ABI v4 guest on `wg-sdk`.
//!
//! The module declares the request-header plan and allows every request head.
//! Replace `inspect` with your policy; `plugin!` generates the exports and the
//! panic handler, and the same function runs under `cargo test` through the
//! native harness.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::{plugin, Ctx, Phase, Verdict};

plugin!(wg_sdk::caps::HTTP_HEADERS, inspect);

fn inspect(ctx: &mut Ctx<'_>) -> Verdict {
    match ctx.phase() {
        Phase::RequestHeaders => {
            if ctx.request_line().is_some() {
                Verdict::ALLOW
            } else {
                Verdict::DENY
            }
        }
        Phase::RequestBody
        | Phase::ResponseHeaders
        | Phase::ResponseBody
        | Phase::SseEvent
        | Phase::Opaque => Verdict::DENY,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use wg_sdk::testing::{self, Test};

    #[test]
    fn allows_a_request_head() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let mut test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch);
        test.request_line = Some(wg_sdk::RequestLine {
            method: b"GET",
            target: b"/",
            version: b"HTTP/1.1",
        });
        assert_eq!(testing::run(test, inspect).verdict, Verdict::ALLOW);
    }

    #[test]
    fn denies_other_phases() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::Opaque, b"x", &mut out, &mut scratch);
        assert_eq!(testing::run(test, inspect).verdict, Verdict::DENY);
    }
}
