//! `secret_redact` masks declared JSON fields in a whole buffered message body.
//!
//! The guest is the ABI v4 conformance target for C15: it declares
//! `CapBodyReplace`, receives exactly one `First | Last` body event per message
//! under `body_mode: buffered`, and returns the complete rewritten body through
//! OUT section 11. The kernel recomputes `Content-Length`.
//!
//! The policy masks the raw bytes of string values whose object key is in
//! [`SECRET_KEYS`] with `*`. Length is preserved, which keeps every occurrence
//! aligned and makes the replacement easy to check. A body that is
//! structurally malformed, or is larger than [`MAX_BODY`], is denied.
//!
//! This is the SDK-level counterpart of the raw `wg-common` guest in
//! `plugins/examples/http_body_guard`.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_sdk::{caps, json::strings, matcher::Matcher, plugin, Ctx, Phase, Verdict};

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
    caps::HTTP_HEADERS | caps::BODY_REPLACE,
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
        Phase::RequestBody | Phase::ResponseBody => redact(ctx),
        Phase::Opaque => Verdict::DENY,
        // The buffered guest does not declare CapSSEEvents; fail closed.
        Phase::SseEvent => Verdict::DENY,
    }
}

fn redact(ctx: &mut Ctx<'_>) -> Verdict {
    if ctx.body().len() > MAX_BODY {
        return Verdict::DENY;
    }
    let mut out = ctx.out();
    match out.rewrite_body(mask) {
        Ok(()) => Verdict::ALLOW,
        Err(_) => Verdict::DENY,
    }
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

    fn run_body<'a>(
        body: &'a [u8],
        out: &'a mut [u8],
        scratch: &'a mut [u8],
    ) -> testing::Outcome<'a> {
        let test = Test::new(Phase::RequestBody, body, out, scratch)
            .with_caps(caps::HTTP_HEADERS | caps::BODY_REPLACE);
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
}
