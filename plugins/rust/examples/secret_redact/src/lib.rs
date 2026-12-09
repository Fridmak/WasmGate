//! `secret_redact` masks declared JSON fields in a buffered message body and
//! detects them across body-unit boundaries in framed mode.
//!
//! The guest is the ABI v4 conformance target for C1: it declares `CapSpans`,
//! receives exactly one `First | Last` body event per message under
//! `body_mode: buffered`, and returns the fresh-body ranges of secret string
//! values through OUT section 9. The kernel masks those ranges in place, so the
//! body length and `Content-Length` stay unchanged.
//!
//! A listener with `overlap_bytes > 0` (C13) sends more than one body event and
//! declares `CapOverlap`. The policy then works in detection-only mode: it
//! scans `overlap + fresh` for a quoted secret key and returns `DENY` when one
//! is present. It does not try to mask bytes that were already forwarded (I13.3).
//!
//! The policy names the raw bytes of string values whose object key is in
//! [`SECRET_KEYS`] for masking with `*`. Length is preserved, which keeps every
//! occurrence aligned and makes the replacement easy to check. A value longer
//! than [`MAX_SPAN_LEN`] is split into several records; a body that is
//! structurally malformed, needs more than [`MAX_SPANS`] records, or is larger
//! than [`MAX_BODY`] is denied.
//!
//! The same guest masks the first `Authorization` header of a request or
//! response head through OUT section 10 when the listener enables
//! `header_ops`. A head without that header is allowed without an effect.
//!
//! This is the SDK-level counterpart of the raw `wg-common` guest in
//! `plugins/rust/examples/http_body_guard`.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::wg_common::v4::{MAX_SPANS, MAX_SPAN_LEN};
use wg_sdk::{
    caps, json::strings, matcher::Matcher, plugin, Ctx, HeaderOp, Payload, Phase, Verdict,
};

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
    caps::HTTP_HEADERS | caps::SPANS | caps::OVERLAP | caps::HEADER_OPS,
    handle,
    80 * 1024,
    40 * 1024
);

fn handle(ctx: &mut Ctx<'_>) -> Verdict {
    if ctx.flags().truncated() {
        return Verdict::DENY;
    }
    match ctx.phase() {
        Phase::RequestHeaders | Phase::ResponseHeaders => redact_authorization(ctx),
        Phase::RequestBody | Phase::ResponseBody => body(ctx),
        Phase::Opaque => Verdict::DENY,
        // The guest does not declare CapSSEEvents; fail closed.
        Phase::SseEvent => Verdict::DENY,
    }
}

/// Masks the value of the first `Authorization` header of a head event.
///
/// The host builds the header index, so the operation names the entry the
/// kernel masks in place; the head length stays unchanged. The name is
/// compared ignoring ASCII case. A head without the header allows without an
/// effect, and a failed effect write denies the event.
fn redact_authorization(ctx: &mut Ctx<'_>) -> Verdict {
    let found = ctx
        .headers()
        .iter()
        .enumerate()
        .find(|(_, (name, _))| wg_sdk::wg_common::eq_ci(name, b"Authorization"));
    let Some((index, _)) = found else {
        return Verdict::ALLOW;
    };
    let Ok(index) = u16::try_from(index) else {
        return Verdict::DENY;
    };
    match ctx.out().header_ops(&[HeaderOp::mask(index)]) {
        Ok(()) => Verdict::ALLOW,
        Err(_) => Verdict::DENY,
    }
}

fn body(ctx: &mut Ctx<'_>) -> Verdict {
    if ctx.body().len() > MAX_BODY {
        return Verdict::DENY;
    }
    // A single complete event with no overlap is the buffered contract: name
    // fresh spans. Any other shape is a framed stream where masking spans could
    // cover bytes that were already forwarded, so a secret key is a deny.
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
    let body = ctx.body();
    let mut ranges = [(0usize, 0usize); MAX_SPANS];
    let Some(count) = secret_ranges(body, &mut ranges) else {
        return Verdict::DENY;
    };
    if count == 0 {
        return Verdict::ALLOW;
    }
    match ctx.out().spans(&ranges[..count]) {
        Ok(()) => Verdict::ALLOW,
        Err(_) => Verdict::DENY,
    }
}

/// Collects the fresh-body ranges of secret string values into `ranges`.
///
/// The scanner reports each string's container depth. A secret key arms the
/// next value string at the same depth; a deeper string is inside an object or
/// array and is not the direct value. A value longer than [`MAX_SPAN_LEN`] is
/// emitted as consecutive records of at most that length. An empty value
/// produces no record.
///
/// Returns the record count, or `None` when the scan fails or the body needs
/// more records than `ranges` holds.
fn secret_ranges(body: &[u8], ranges: &mut [(usize, usize)]) -> Option<usize> {
    let mut count = 0;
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
            continue;
        }
        if pending != Some(item.depth) {
            continue;
        }
        pending = None;
        let mut start = item.start;
        while start < item.end {
            if count == ranges.len() {
                return None;
            }
            let end = start.saturating_add(MAX_SPAN_LEN).min(item.end);
            ranges[count] = (start, end);
            count += 1;
            start = end;
        }
    }
    scan.finish().ok()?;
    Some(count)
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

#[cfg(test)]
mod tests {
    use super::*;
    use wg_sdk::testing::{self, Test};

    fn first_last() -> wg_sdk::Flags {
        wg_sdk::Flags::from_bits(wg_sdk::Flags::FIRST.bits() | wg_sdk::Flags::LAST.bits())
    }

    /// Capabilities the guest declares; the fake context starts with them so a
    /// policy branch that writes an effect finds its capability.
    const GUEST_CAPS: i64 = caps::HTTP_HEADERS | caps::SPANS | caps::OVERLAP | caps::HEADER_OPS;

    fn run_body<'a>(
        body: &'a [u8],
        out: &'a mut [u8],
        scratch: &'a mut [u8],
    ) -> testing::Outcome<'a> {
        let test = Test::new(Phase::RequestBody, body, out, scratch)
            .with_flags(first_last())
            .with_caps(GUEST_CAPS);
        testing::run(test, handle)
    }

    /// Copies `body` and masks the spans the guest named, independently of the
    /// guest's own scanning code.
    fn masked<'b>(body: &[u8], outcome: &testing::Outcome<'_>, out: &'b mut [u8]) -> &'b [u8] {
        out[..body.len()].copy_from_slice(body);
        for span in testing::spans(outcome.spans) {
            let start = span.off as usize;
            let end = start + span.len as usize;
            out[start..end].fill(b'*');
        }
        &out[..body.len()]
    }

    #[test]
    fn masks_declared_string_values() {
        let body = br#"{"user":"alice","password":"hunter2"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        let mut masked_buf = [0u8; 128];
        assert_eq!(
            masked(body, &outcome, &mut masked_buf),
            &br#"{"user":"alice","password":"*******"}"#[..]
        );
    }

    #[test]
    fn masks_nested_and_case_insensitive_keys() {
        let body = br#"{"auth":{"Token":"abc123"},"list":[{"secret":"s3cr3t"}],"ok":true}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        let mut masked_buf = [0u8; 128];
        assert_eq!(
            masked(body, &outcome, &mut masked_buf),
            &br#"{"auth":{"Token":"******"},"list":[{"secret":"******"}],"ok":true}"#[..]
        );
    }

    #[test]
    fn keys_match_by_name_not_by_substring() {
        let body = br#"{"mypassword":"keep","password":"mask"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        let mut masked_buf = [0u8; 128];
        assert_eq!(
            masked(body, &outcome, &mut masked_buf),
            &br#"{"mypassword":"keep","password":"****"}"#[..]
        );
    }

    #[test]
    fn masks_every_occurrence_at_every_offset() {
        // The declared name moves through the body as the padding grows. The
        // whole body is one event, so the spans must not depend on alignment.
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
            let mut masked_buf = [0u8; 160];
            let replaced = masked(&body[..len], &outcome, &mut masked_buf);
            assert_eq!(replaced.len(), len);
            assert!(wg_sdk::wg_common::contains(
                replaced,
                br#""secret":"*****""#
            ));
        }
    }

    #[test]
    fn leaves_non_string_and_empty_values_alone() {
        let body = br#"{"password":123,"token":null,"empty":"","other":"keep","flag":false}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(testing::spans(outcome.spans).count(), 0);
        assert_eq!(outcome.written, 0);
    }

    #[test]
    fn empty_span_set_allows_without_an_effect() {
        let body = br#"{"user":"alice","note":"keep"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(outcome.spans, None);
        assert_eq!(outcome.written, 0);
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
            assert_eq!(outcome.written, 0);
        }
    }

    #[test]
    fn accepts_a_body_at_the_limit_and_rejects_above_it() {
        let mut body = [b'x'; MAX_BODY + 1];
        body[..8].copy_from_slice(br#"{"pad":""#);
        body[MAX_BODY - 15..MAX_BODY].copy_from_slice(br#"","secret":"v"}"#);

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let over = run_body(&body, &mut out, &mut scratch);
        assert_eq!(over.verdict, Verdict::DENY);

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let at_limit = run_body(&body[..MAX_BODY], &mut out, &mut scratch);
        assert_eq!(at_limit.verdict, Verdict::ALLOW);
        assert_eq!(testing::spans(at_limit.spans).count(), 1);
    }

    #[test]
    fn splits_a_long_value_into_bounded_records() {
        let mut body = [b'a'; 1213];
        body[..11].copy_from_slice(br#"{"secret":""#);
        body[1211] = b'"';
        body[1212] = b'}';

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(&body, &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        let mut spans = testing::spans(outcome.spans);
        let first = spans.next().unwrap();
        let second = spans.next().unwrap();
        assert!(spans.next().is_none());
        assert_eq!((first.off, first.len), (11, 1024));
        assert_eq!((second.off, second.len), (11 + 1024, 1200 - 1024));

        let mut masked_buf = [0u8; 1213];
        let replaced = masked(&body, &outcome, &mut masked_buf);
        assert_eq!(replaced[11..1211], [b'*'; 1200][..]);
        assert_eq!(replaced[0], b'{');
        assert_eq!(replaced[1211], b'"');
        assert_eq!(replaced[1212], b'}');
    }

    #[test]
    fn rejects_more_than_the_span_limit() {
        // 129 one-byte secret values: one record each, one over the limit.
        let mut body = [0u8; 2048];
        let mut len = 0;
        body[len] = b'{';
        len += 1;
        let entry = br#""secret":"x""#;
        for i in 0..129 {
            if i != 0 {
                body[len] = b',';
                len += 1;
            }
            body[len..len + entry.len()].copy_from_slice(entry);
            len += entry.len();
        }
        body[len] = b'}';
        len += 1;

        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = run_body(&body[..len], &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::DENY);
        assert_eq!(outcome.written, 0);
    }

    #[test]
    fn masked_output_stays_valid_json() {
        let body = br#"{"secret":"a\"b\\c\u0041","keep":1}"#;
        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let first = run_body(body, &mut out, &mut scratch);
        assert_eq!(first.verdict, Verdict::ALLOW);
        let mut masked_buf = [0u8; 96];
        let expected = masked(body, &first, &mut masked_buf);
        let mut expected_copy = [0u8; 96];
        expected_copy[..expected.len()].copy_from_slice(expected);
        let len = expected.len();

        let mut out = [0u8; 96];
        let mut scratch = [0u8; 96];
        let second = run_body(&expected_copy[..len], &mut out, &mut scratch);
        assert_eq!(second.verdict, Verdict::ALLOW);
        let mut second_buf = [0u8; 96];
        assert_eq!(
            masked(&expected_copy[..len], &second, &mut second_buf),
            &expected_copy[..len]
        );
    }

    #[test]
    fn masks_the_authorization_header() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch)
            .with_headers(&[
                (b"Host", b"example.test"),
                (b"Authorization", b"Bearer secret"),
            ])
            .with_caps(GUEST_CAPS);
        let outcome = testing::run(test, handle);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert!(outcome.written > 0);
        let mut ops = testing::header_ops(outcome.header_ops);
        assert_eq!(ops.next(), Some(HeaderOp::mask(1)));
        assert_eq!(ops.next(), None);
    }

    #[test]
    fn authorization_name_matches_ignoring_ascii_case() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::ResponseHeaders, b"", &mut out, &mut scratch)
            .with_headers(&[(b"authorization", b"Bearer secret")])
            .with_caps(GUEST_CAPS);
        let outcome = testing::run(test, handle);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        let mut ops = testing::header_ops(outcome.header_ops);
        assert_eq!(ops.next(), Some(HeaderOp::mask(0)));
        assert_eq!(ops.next(), None);
    }

    #[test]
    fn allows_a_head_without_authorization() {
        let mut out = [0u8; 64];
        let mut scratch = [0u8; 64];
        let test = Test::new(Phase::RequestHeaders, b"", &mut out, &mut scratch)
            .with_headers(&[(b"Host", b"example.test"), (b"Accept", b"text/plain")])
            .with_caps(GUEST_CAPS);
        let outcome = testing::run(test, handle);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(outcome.header_ops, None);
        assert_eq!(outcome.written, 0);
    }

    #[test]
    fn opaque_is_denied() {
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
            .with_caps(GUEST_CAPS);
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
        assert_eq!(testing::spans(without.spans).count(), 0);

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
    fn a_whole_event_without_overlap_still_redacts() {
        let body = br#"{"password":"hunter2"}"#;
        let mut out = [0u8; 128];
        let mut scratch = [0u8; 128];
        let outcome = framed(body, &[], first_last(), &mut out, &mut scratch);
        assert_eq!(outcome.verdict, Verdict::ALLOW);
        assert_eq!(testing::spans(outcome.spans).count(), 1);
    }
}
