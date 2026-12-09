//! `secret_redact` masks declared JSON fields in a whole buffered message body.
//!
//! The guest is the ABI v4 conformance target for C15: it declares
//! `CapBodyReplace`, receives exactly one `First | Last` body event per message
//! under `body_mode: buffered`, and returns the complete rewritten body through
//! OUT section 11. The kernel recomputes `Content-Length`.
//!
//! The parser validates JSON syntax and replaces the bytes of string values
//! whose object key is in [`SECRET_KEYS`] with `*`. Length is preserved, which
//! keeps every occurrence aligned and makes the replacement easy to check. A
//! body that is not valid JSON, or is larger than [`MAX_BODY`], is denied.

#![no_std]
#![cfg_attr(not(target_arch = "wasm32"), allow(dead_code))]

use wg_common::{self as wg, v4};

// IN must cover the buffered IN window; OUT must cover one replacement. The
// host derives both from the listener's max_buffered_body (32 KiB here).
#[cfg(target_arch = "wasm32")]
wg::wg_v4_plugin_window!(
    v4::CAP_HTTP_HEADERS | v4::CAP_BODY_REPLACE,
    handle,
    80 * 1024,
    40 * 1024
);

/// Largest complete body this guest accepts.
const MAX_BODY: usize = 32 * 1024;

/// Object keys whose string values are masked, compared case-insensitively.
const SECRET_KEYS: &[&[u8]] = &[
    b"password",
    b"token",
    b"secret",
    b"api_key",
    b"authorization",
    b"access_token",
    b"refresh_token",
];

/// Scratch buffer for one masked body. The host serializes calls per instance,
/// so one static buffer is safe.
static mut SCRATCH: [u8; MAX_BODY] = [0; MAX_BODY];

fn handle(call: v4::Call, event: v4::Event<'_>, out: &mut v4::Output<'_>) -> i32 {
    if call.flags.contains(v4::Flags::TRUNCATED) {
        return v4::DENY;
    }
    match call.phase {
        v4::Phase::RequestHeaders | v4::Phase::ResponseHeaders => v4::ALLOW,
        v4::Phase::RequestBody | v4::Phase::ResponseBody => redact(&event, out),
        v4::Phase::Opaque => v4::DENY,
        // The whole-body guest does not declare CapSSEEvents; fail closed on
        // phase 6. This arm exists only to keep the match exhaustive.
        v4::Phase::SseEvent => v4::DENY,
    }
}

fn redact(event: &v4::Event<'_>, out: &mut v4::Output<'_>) -> i32 {
    let body = event.whole_body();
    if body.len() > MAX_BODY {
        return v4::DENY;
    }
    // SAFETY: the engine invokes at most one call per instance at a time, and
    // the slice is bounded by the static array.
    let scratch = unsafe {
        core::slice::from_raw_parts_mut(core::ptr::addr_of_mut!(SCRATCH).cast(), MAX_BODY)
    };
    let Some(n) = mask_json(body, &mut scratch[..body.len()]) else {
        return v4::DENY;
    };
    if out.body_replace(&scratch[..n]) {
        v4::ALLOW
    } else {
        v4::DENY
    }
}

/// Copies `body` into `out` and masks the string values of declared keys. It
/// returns the body length, or None when the JSON is invalid or does not fit.
fn mask_json(body: &[u8], out: &mut [u8]) -> Option<usize> {
    if out.len() < body.len() {
        return None;
    }
    out[..body.len()].copy_from_slice(body);
    let mut parser = Parser {
        bytes: body,
        pos: 0,
    };
    parser.value(out, false, 0)?;
    parser.skip_ws();
    if parser.pos != body.len() {
        return None;
    }
    Some(body.len())
}

struct Parser<'a> {
    bytes: &'a [u8],
    pos: usize,
}

impl Parser<'_> {
    fn skip_ws(&mut self) {
        while let Some(&b) = self.bytes.get(self.pos) {
            match b {
                b' ' | b'\t' | b'\r' | b'\n' => self.pos += 1,
                _ => return,
            }
        }
    }

    fn value(&mut self, out: &mut [u8], mask: bool, depth: u8) -> Option<()> {
        if depth > 32 {
            return None;
        }
        self.skip_ws();
        match *self.bytes.get(self.pos)? {
            b'{' => self.object(out, depth + 1),
            b'[' => self.array(out, depth + 1),
            b'"' => {
                let (start, end) = self.string()?;
                if mask {
                    for byte in &mut out[start + 1..end] {
                        *byte = b'*';
                    }
                }
                Some(())
            }
            b't' => self.literal(b"true"),
            b'f' => self.literal(b"false"),
            b'n' => self.literal(b"null"),
            b'-' | b'0'..=b'9' => self.number(),
            _ => None,
        }
    }

    /// Validates one string and returns the byte span between its quotes.
    fn string(&mut self) -> Option<(usize, usize)> {
        if self.bytes.get(self.pos) != Some(&b'"') {
            return None;
        }
        let start = self.pos;
        self.pos += 1;
        loop {
            match *self.bytes.get(self.pos)? {
                b'"' => {
                    let end = self.pos;
                    self.pos += 1;
                    return Some((start, end));
                }
                b'\\' => {
                    self.pos += 1;
                    match *self.bytes.get(self.pos)? {
                        b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => {
                            self.pos += 1;
                        }
                        b'u' => {
                            self.pos += 1;
                            for _ in 0..4 {
                                if !self.bytes.get(self.pos)?.is_ascii_hexdigit() {
                                    return None;
                                }
                                self.pos += 1;
                            }
                        }
                        _ => return None,
                    }
                }
                0x00..=0x1f => return None,
                _ => self.pos += 1,
            }
        }
    }

    fn literal(&mut self, lit: &[u8]) -> Option<()> {
        if self.bytes.get(self.pos..self.pos + lit.len())? == lit {
            self.pos += lit.len();
            Some(())
        } else {
            None
        }
    }

    fn number(&mut self) -> Option<()> {
        if self.bytes.get(self.pos) == Some(&b'-') {
            self.pos += 1;
        }
        match *self.bytes.get(self.pos)? {
            b'0' => self.pos += 1,
            b'1'..=b'9' => {
                self.pos += 1;
                while self.bytes.get(self.pos).is_some_and(u8::is_ascii_digit) {
                    self.pos += 1;
                }
            }
            _ => return None,
        }
        if self.bytes.get(self.pos) == Some(&b'.') {
            self.pos += 1;
            let start = self.pos;
            while self.bytes.get(self.pos).is_some_and(u8::is_ascii_digit) {
                self.pos += 1;
            }
            if self.pos == start {
                return None;
            }
        }
        if matches!(self.bytes.get(self.pos), Some(&b'e') | Some(&b'E')) {
            self.pos += 1;
            if matches!(self.bytes.get(self.pos), Some(&b'+') | Some(&b'-')) {
                self.pos += 1;
            }
            let start = self.pos;
            while self.bytes.get(self.pos).is_some_and(u8::is_ascii_digit) {
                self.pos += 1;
            }
            if self.pos == start {
                return None;
            }
        }
        Some(())
    }

    fn object(&mut self, out: &mut [u8], depth: u8) -> Option<()> {
        self.pos += 1;
        self.skip_ws();
        if self.bytes.get(self.pos) == Some(&b'}') {
            self.pos += 1;
            return Some(());
        }
        loop {
            self.skip_ws();
            let (key_start, key_end) = self.string()?;
            let key = &self.bytes[key_start + 1..key_end];
            let sensitive = SECRET_KEYS.iter().any(|name| wg::eq_ci(key, name));
            self.skip_ws();
            if self.bytes.get(self.pos) != Some(&b':') {
                return None;
            }
            self.pos += 1;
            self.value(out, sensitive, depth)?;
            self.skip_ws();
            match *self.bytes.get(self.pos)? {
                b',' => self.pos += 1,
                b'}' => {
                    self.pos += 1;
                    return Some(());
                }
                _ => return None,
            }
        }
    }

    fn array(&mut self, out: &mut [u8], depth: u8) -> Option<()> {
        self.pos += 1;
        self.skip_ws();
        if self.bytes.get(self.pos) == Some(&b']') {
            self.pos += 1;
            return Some(());
        }
        loop {
            self.value(out, false, depth)?;
            self.skip_ws();
            match *self.bytes.get(self.pos)? {
                b',' => self.pos += 1,
                b']' => {
                    self.pos += 1;
                    return Some(());
                }
                _ => return None,
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn mask(input: &[u8], out: &mut [u8]) -> Option<usize> {
        mask_json(input, out)
    }

    #[test]
    fn masks_declared_string_values() {
        let body = br#"{"user":"alice","password":"hunter2"}"#;
        let mut out = [0u8; 128];
        let n = mask(body, &mut out).unwrap();
        assert_eq!(&out[..n], br#"{"user":"alice","password":"*******"}"#);
    }

    #[test]
    fn masks_nested_and_case_insensitive_keys() {
        let body = br#"{"auth":{"Token":"abc123"},"list":[{"secret":"s3cr3t"}],"ok":true}"#;
        let mut out = [0u8; 128];
        let n = mask(body, &mut out).unwrap();
        assert_eq!(
            &out[..n],
            br#"{"auth":{"Token":"******"},"list":[{"secret":"******"}],"ok":true}"#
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
            let n = mask(&body[..len], &mut out).unwrap();
            assert_eq!(n, len);
            assert!(wg::contains(&out[..n], br#""secret":"*****""#));
        }
    }

    #[test]
    fn leaves_non_string_and_unknown_values_alone() {
        let body = br#"{"password":123,"token":null,"other":"keep","flag":false}"#;
        let mut out = [0u8; 128];
        let n = mask(body, &mut out).unwrap();
        assert_eq!(&out[..n], body);
    }

    #[test]
    fn rejects_invalid_json() {
        for body in [
            &br#"{"password":"#[..],
            br#"{"password":"open""#,
            br#"{"password":"a",}"#,
            br#"["unterminated"#,
            br#"{"password":"line
break"}"#,
            br#"{"password":01}"#,
            br#"true false"#,
        ] {
            let mut out = [0u8; 64];
            assert!(mask(body, &mut out).is_none(), "accepted {:?}", body);
        }
    }

    #[test]
    fn rejects_bodies_above_the_output_buffer() {
        let body = br#"{"password":"value"}"#;
        let mut out = [0u8; 8];
        assert!(mask(body, &mut out).is_none());
    }

    #[test]
    fn masked_output_stays_valid_json() {
        let body = br#"{"secret":"a\"b\\c\u0041","keep":1}"#;
        let mut out = [0u8; 96];
        let n = mask(body, &mut out).unwrap();
        let mut again = [0u8; 96];
        assert_eq!(mask(&out[..n], &mut again), Some(n));
        assert!(!wg::contains(&out[..n], b"a"));
    }
}
