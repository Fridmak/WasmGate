//! `secret_redact` masks declared JSON fields in a whole buffered message body
//! and detects them across body-unit boundaries in framed mode.
//!
//! The guest is the ABI v4 conformance target for C15: it declares
//! `CapBodyReplace`, receives exactly one `First | Last` body event per message
//! under `body_mode: buffered`, and returns the complete rewritten body through
//! OUT section 11. The kernel recomputes `Content-Length`.
//!
//! A listener with `overlap_bytes > 0` (C13) sends more than one body event and
//! declares `CapOverlap`. The policy then works in detection-only mode: it
//! scans `overlap + fresh` for a quoted secret key and returns `DENY` when one
//! is present. It does not try to mask bytes that were already forwarded (I13.3).
//!
//! The policy masks the raw bytes of string values whose object key is in
//! [`SECRET_KEYS`] with `*`. Length is preserved, which keeps every occurrence
//! aligned and makes the replacement easy to check. A body that is
//! structurally malformed, or is larger than [`MAX_BODY`], is denied.
//!
//! This is the SDK-level counterpart of the raw `wg-common` guest in
//! `plugins/rust/examples/http_body_guard`.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::{caps, json::strings, matcher::Matcher, plugin, Ctx, Payload, Phase, Verdict};

/// Largest complete body this guest accepts.
const MAX_BODY: usize = 32 * 1024;

/// Object keys whose string values are masked, compared case-insensitively.
const SECRET_KEYS: Matcher<'static> = Matcher::new(&[
    b"password",
    b"token",
    b"secret",
    b"api_key",
    b"authorization",
    b"access_token",
    b"refresh_token",
]);

plugin!(
    caps::HTTP_HEADERS | caps::BODY_REPLACE | caps::OVERLAP,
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
        Phase::RequestBody | Phase::ResponseBody => body(ctx),
        Phase::Opaque => Verdict::DENY,
        // The guest does not declare CapSSEEvents; fail closed.
        Phase::SseEvent => Verdict::DENY,
    }
}

fn body(ctx: &mut Ctx<'_>) -> Verdict {
    if ctx.body().len() > MAX_BODY {
        return Verdict::DENY;
    }
    // A single complete event with no overlap is the buffered contract: mask
    // in place through OUT section 11. Any other shape is a framed stream
    // where masking is not available, so a secret key is a deny.
    if ctx.flags().first() && ctx.flags().last() && ctx.overlap().is_empty() {
        return redact(ctx);
    }
    if contains_secret_key(ctx.payload()) {
        Verdict::DENY
    } else {
        Verdict::ALLOW
    }
}

fn redact(ctx: &mut Ctx<'_>) -> Verdict {
    let mut out = ctx.out();
    match out.rewrite_body(mask) {
        Ok(()) => Verdict::ALLOW,
        Err(_) => Verdict::DENY,
    }
}

/// Returns `true` when the combined overlap and fresh bytes contain a quoted
/// declared key followed by a colon. The search crosses the unit boundary, so
/// a key split over two chunks is found once enough overlap is retained.
fn contains_secret_key(payload: Payload<'_>) -> bool {
    for key in SECRET_KEYS.patterns() {
        let mut from = 0;
        while let Some(start) = payload.find_ci_from(key, from) {
            if quoted_key(payload, start, key.len()) {
                return true;
            }
            from = start + 1;
        }
    }
    false
}

/// Checks the bytes around one key occurrence: a leading quote, a trailing
/// quote, optional ASCII whitespace and a colon. This keeps value substrings
/// such as `"mypassword"` from matching `password`.
fn quoted_key(payload: Payload<'_>, start: usize, len: usize) -> bool {
    let Some(quote) = start.checked_sub(1) else {
        return false;
    };
    if payload.byte(quote) != Some(b'"') || payload.byte(start + len) != Some(b'"') {
        return false;
    }
    let mut i = start + len + 1;
    while let Some(byte) = payload.byte(i) {
        match byte {
            b' ' | b'\t' | b'\r' | b'\n' => i += 1,
            b':' => return true,
            _ => return false,
        }
    }
    false
}

/// Copies the body and masks string values that belong to a secret key.
///
/// The scanner reports each string's container depth. A secret key arms the
/// next value string at the same depth; a deeper string is inside an object or
/// array and is not the direct value.
fn mask(body: &[u8], out: &mut [u8]) -> Option<usize> {
    out.get_mut(..body.len())?.copy_from_slice(body);
    let mut pending: Option<u16> = None;
    let mut scan = strings::iter(body);
    while let Some(item) = scan.next() {
        if item.is_key {
            if pending.is_some_and(|depth| item.depth <= depth) {
                pending = None;
            }
            if SECRET_KEYS.is_exact_ci(item.content(body)) {
                pending = Some(item.depth);
            }
        } else if pending == Some(item.depth) {
            out[item.start..item.end].fill(b'*');
            pending = None;
        }
    }
    scan.finish().ok()?;
    Some(body.len())
}

#[cfg(test)]
mod tests {
    use super::*;
    use wg_sdk::testing::{self, Test};

    fn first_last() -> wg_sdk::Flags {
        wg_sdk::Flags::from_bits(wg_sdk::Flags::FIRST.bits() | wg_sdk::Flags::LAST.bits())
    }

    fn run_body<'a>(
        body: &'a [u8],
        out: &'a mut [u8],
        scratch: &'a mut [u8],
    ) -> testing::Outcome<'a> {
        let test = Test::new(Phase::RequestBody, body, out, scratch)
            .with_flags(first_last())
            .with_caps(caps::HTTP_HEADERS | caps::BODY_REPLACE | caps::OVERLAP);
        testing::run(test, handle)
    }

    #[test]
    fn masks_declared_string_values() {
        let body = br#"{"user":"alice","password":"hunter2"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(
            outcome.body_replace,
            Some(&br#"{"user":"alice","password":"*******"}"#[..])
        );
    }

    #[test]
    fn masks_nested_and_case_insensitive_keys() {
        let body = br#"{"auth":{"Token":"abc123"},"list":[{"secret":"s3cr3t"}],"ok":true}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(
            outcome.body_replace,
            Some(&br#"{"auth":{"Token":"******"},"list":[{"secret":"******"}],"ok":true}"#[..])
        );
    }

    #[test]
    fn keys_match_by_name_not_by_substring() {
        let body = br#"{"mypassword":"keep","password":"mask"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(
            outcome.body_replace,
            Some(&br#"{"mypassword":"keep","password":"****"}"#[..])
        );
    }

    #[test]
    fn masks_every_occurrence_at_every_offset() {
        // The declared name moves through the body as the padding grows. The
        // whole body is one event, so the mask must not depend on alignment.
        for pad in 0..64usize {
            let mut body = [0u8; 160];
            let mut len = 0;
            body[len..len + 8].copy_from_slice(br#"{"pad":""#);
            len += 8;
            for _ in 0..pad {
                body[len] = b'x';
                len += 1;
            }
            body[len..len + 12].copy_from_slice(br#"","secret":""#);
            len += 12;
            body[len..len + 5].copy_from_slice(b"value");
            len += 5;
            body[len..len + 2].copy_from_slice(br#""}"#);
            len += 2;

            let mut out = [0u8; 160];
            let mut scratch = [0u8; 160];
            let outcome = run_body(&body[..len], &mut out, &mut scratch);
            assert_eq!(outcome.verdict, Verdict::ALLOW);
            let replaced = outcome.body_replace.unwrap();
            assert_eq!(replaced.len(), len);
            assert!(wg_sdk::wg_common::contains(
                replaced,
                br#""secret":"*****""#
            ));
        }
    }

    #[test]
    fn leaves_non_string_and_unknown_values_alone() {
        let body = br#"{"password":123,"token":null,"other":"keep","flag":false}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(outcome.body_replace, Some(&body[..]));
    }

    #[test]
    fn rejects_malformed_json() {
        for body in [
            &br#"{"password":"#[..],
            br#"{"password":"open""#,
            br#"{"password":"a",}"#,
            br#"["unterminated"#,
            br#"{"password":"line
break"}"#,
            br#"{"password":"\q"}"#,
            br#"{"password":"\u00zz"}"#,
        ] {
            let mut out = [0u8; 128];
            let mut scratch = [0u8; 128];
            let outcome = run_body(body, &mut out, &mut scratch);
            assert_eq!(outcome.verdict, Verdict::DENY, "accepted {:?}", body);
            assert_eq!(outcome.body_replace, None);
        }
    }

    #[test]
    fn rejects_bodies_above_the_scratch_buffer() {
        let body = br#"{"password":"value"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 8];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::DENY);
    }

    #[test]
    fn masked_output_stays_valid_json() {
        let body = br#"{"secret":"a\"b\\c\u0041","keep":1}"#;
        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let first = run_body(body, &mut out, &mut scratch);
        assert_eq!(first.verdict, Verdict::ALLOW);
        let len = first.body_replace.unwrap().len();
        let mut expected = [0u8; 96];
        expected[..len].copy_from_slice(first.body_replace.unwrap());

        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let second = run_body(&expected[..len], &mut out, &mut scratch);
        assert_eq!(second.verdict, Verdict::ALLOW);
        assert_eq!(second.body_replace, Some(&expected[..len]));
        assert!(!wg_sdk::wg_common::contains(
            second.body_replace.unwrap(),
            b"a"
        ));
    }

    #[test]
    fn header_and_opaque_phases_do_not_rewrite() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch);
        assert_eq!(testing::run(test, handle).verdict, Verdict::ALLOW);

        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::Opaque, b"x", &mut out, &mut scratch);
        assert_eq!(testing::run(test, handle).verdict, Verdict::DENY);
    }

    #[test]
    fn truncated_events_are_denied() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::RequestBody, b"{}", &mut out, &mut scratch)
            .with_flags(wg_sdk::Flags::TRUNCATED);
        assert_eq!(testing::run(test, handle).verdict, Verdict::DENY);
    }

    fn framed<'a>(
        body: &'a [u8],
        overlap: &'a [u8],
        flags: wg_sdk::Flags,
        out: &'a mut [u8],
        scratch: &'a mut [u8],
    ) -> testing::Outcome<'a> {
        let test = Test::new(Phase::RequestBody, body, out, scratch)
            .with_flags(flags)
            .with_overlap(overlap)
            .with_caps(caps::HTTP_HEADERS | caps::BODY_REPLACE | caps::OVERLAP);
        testing::run(test, handle)
    }

    #[test]
    fn detects_a_key_split_at_every_position() {
        let body = br#"{"password":"hunter2"}"#;
        for cut in 2..=10 {
            let mut out = [0u8; 128];
            let mut scratch = [0u8; 128];
            let first = framed(
                body[..cut].as_ref(),
                &[],
                wg_sdk::Flags::FIRST,
                &mut out,
                &mut scratch,
            );
            assert_eq!(
                first.verdict,
                Verdict::ALLOW,
                "cut {cut} denied before the boundary"
            );

            let mut out = [0u8; 128];
            let mut scratch = [0u8; 128];
            let second = framed(
                &body[cut..],
                &body[..cut],
                wg_sdk::Flags::LAST,
                &mut out,
                &mut scratch,
            );
            assert_eq!(
                second.verdict,
                Verdict::DENY,
                "cut {cut} missed with full overlap"
            );
        }
    }

    #[test]
    fn a_split_key_needs_overlap() {
        let body = br#"{"password":"hunter2"}"#;
        let cut = 6; // inside "password"
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let first = framed(
            body[..cut].as_ref(),
            &[],
            wg_sdk::Flags::FIRST,
            &mut out,
            &mut scratch,
        );
        assert_eq!(first.verdict, Verdict::ALLOW);

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let without = framed(
            &body[cut..],
            &[],
            wg_sdk::Flags::LAST,
            &mut out,
            &mut scratch,
        );
        assert_eq!(without.verdict, Verdict::ALLOW, "detected without overlap");

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let with = framed(
            &body[cut..],
            &body[..cut],
            wg_sdk::Flags::LAST,
            &mut out,
            &mut scratch,
        );
        assert_eq!(with.verdict, Verdict::DENY);
    }

    #[test]
    fn detects_a_three_way_key_split() {
        let body = br#"{"authorization":"token"}"#;
        let cuts = [2, 7];
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        assert_eq!(
            framed(
                &body[..cuts[0]],
                &[],
                wg_sdk::Flags::FIRST,
                &mut out,
                &mut scratch
            )
            .verdict,
            Verdict::ALLOW
        );

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        assert_eq!(
            framed(
                &body[cuts[0]..cuts[1]],
                &body[..cuts[0]],
                wg_sdk::Flags::NONE,
                &mut out,
                &mut scratch,
            )
            .verdict,
            Verdict::ALLOW
        );

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        assert_eq!(
            framed(
                &body[cuts[1]..],
                &body[..cuts[1]],
                wg_sdk::Flags::LAST,
                &mut out,
                &mut scratch,
            )
            .verdict,
            Verdict::DENY
        );
    }

    #[test]
    fn a_whole_event_without_overlap_still_masks() {
        let body = br#"{"password":"hunter2"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = framed(body, &[], first_last(), &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert!(outcome.body_replace.is_some());
    }
}
