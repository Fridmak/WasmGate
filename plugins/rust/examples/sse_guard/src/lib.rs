//! `sse_guard` is the ABI v4 reference guest for phase 6 (`CapSSEEvents`).
//!
//! With `sse: events` the proxy dispatches one complete `text/event-stream`
//! event per call, ending with the empty line that terminates it. The guest
//! allows both head phases, allows an event unless its body contains the byte
//! substring `blocked`, and denies every phase it is not written for.
//!
//! The policy is a conformance target for the event-aligned path, not a
//! production WAF: it performs a byte search, not an SSE parser, and it writes
//! no OUT effect.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::{caps, plugin, Ctx, Phase, Verdict};

/// Byte substring that makes an event fail the policy.
const BLOCKED_MARKER: &[u8] = b"blocked";

plugin!(
    caps::HTTP_HEADERS | caps::SSE_EVENTS,
    handle,
    80 * 1024,
    40 * 1024
);

fn handle(ctx: &mut Ctx<'_>) -> Verdict {
    if ctx.flags().truncated() {
        return Verdict::DENY;
    }
    match ctx.phase() {
        Phase::RequestHeaders | Phase::ResponseHeaders => Verdict::ALLOW,
        Phase::SseEvent if ctx.payload().contains(BLOCKED_MARKER) => Verdict::DENY,
        Phase::SseEvent => Verdict::ALLOW,
        // The guest does not declare the opaque or body plans; fail closed.
        Phase::RequestBody | Phase::ResponseBody | Phase::Opaque => Verdict::DENY,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use wg_sdk::testing::{self, Test};
    use wg_sdk::Flags;

    /// Capabilities the guest declares. The fake context starts with them, so
    /// the policy sees the same bits the Wasm module exports.
    const GUEST_CAPS: i64 = caps::HTTP_HEADERS | caps::SSE_EVENTS;

    /// The `First | Last` flags of a complete SSE event or head.
    fn first_last() -> Flags {
        Flags::from_bits(Flags::FIRST.bits() | Flags::LAST.bits())
    }

    fn run<'a>(
        phase: Phase,
        body: &'a [u8],
        flags: Flags,
        out: &'a mut [u8],
        scratch: &'a mut [u8],
    ) -> testing::Outcome<'a> {
        let test = Test::new(phase, body, out, scratch)
            .with_flags(flags)
            .with_caps(GUEST_CAPS);
        testing::run(test, handle)
    }

    #[test]
    fn allows_a_clean_event() {
        let event = b"data: hello\n\n";
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let outcome = run(Phase::SseEvent, event, first_last(), &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(outcome.written, 0);
    }

    #[test]
    fn denies_an_event_with_the_blocked_substring() {
        let event = b"event: blocked\ndata: x\n\n";
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let outcome = run(Phase::SseEvent, event, first_last(), &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::DENY);
        assert_eq!(outcome.written, 0);
    }

    #[test]
    fn allows_the_request_and_response_head_phases() {
        for phase in [Phase::RequestHeaders, Phase::ResponseHeaders] {
            let mut out = [0u8; 64];
            let mut scratch = [0u8; 64];
            let outcome = run(phase, b"", first_last(), &mut out, &mut scratch);
            assert_eq!(outcome.verdict, Verdict::ALLOW, "phase {phase:?}");
            assert_eq!(outcome.written, 0);
        }
    }

    #[test]
    fn denies_a_truncated_event() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let outcome = run(
            Phase::SseEvent,
            b"data: hello\n\n",
            Flags::from_bits(first_last().bits() | Flags::TRUNCATED.bits()),
            &mut out,
            &mut scratch,
        );
        assert_eq!(outcome.verdict, Verdict::DENY);
    }

    #[test]
    fn denies_body_and_opaque_phases() {
        for phase in [Phase::RequestBody, Phase::ResponseBody, Phase::Opaque] {
            let mut out = [0u8; 64];
            let mut scratch = [0u8; 64];
            let outcome = run(
                phase,
                b"data: hello\n\n",
                Flags::NONE,
                &mut out,
                &mut scratch,
            );
            assert_eq!(outcome.verdict, Verdict::DENY, "phase {phase:?}");
        }
    }
}
