//! Minimal JSON helpers.
//!
//! This is a byte scanner, not a full JSON parser: it recognizes string
//! literals, their escapes, and the container depth around them. It does not
//! validate numbers, literals, or member separators. Policies that need a
//! stricter gate combine [`strings::Strings::finish`] with their own checks.

/// String-literal scanning with escape and container tracking.
pub mod strings {
    use core::ops::Range;

    /// One JSON string literal.
    ///
    /// `start..end` is the raw content between the quotes. Escapes are left in
    /// place: `"a\"b"` yields the five bytes `a\", b` and the span covers all
    /// of them, so rewriting the span preserves the JSON length.
    #[derive(Clone, Copy, Debug, Eq, PartialEq)]
    pub struct Str {
        /// Inclusive start of the content, after the opening quote.
        pub start: usize,
        /// Exclusive end of the content, before the closing quote.
        pub end: usize,
        /// `true` when the next significant byte after the closing quote is
        /// `:`.
        pub is_key: bool,
        /// Container depth at the string. The outermost object or array is
        /// depth 1.
        pub depth: u16,
    }

    impl Str {
        /// Returns the content span.
        pub const fn span(self) -> Range<usize> {
            self.start..self.end
        }

        /// Returns the raw content bytes from `body`.
        ///
        /// The caller must pass the body this string came from; otherwise this
        /// panics.
        pub fn content<'a>(self, body: &'a [u8]) -> &'a [u8] {
            &body[self.start..self.end]
        }
    }

    /// A structural failure found while scanning.
    #[derive(Clone, Copy, Debug, Eq, PartialEq)]
    pub enum Error {
        /// A string is not closed before the end of the body.
        UnterminatedString {
            /// Offset of the opening quote.
            at: usize,
        },
        /// A backslash is followed by an invalid escape.
        BadEscape {
            /// Offset of the backslash.
            at: usize,
        },
        /// A string contains a raw control byte (U+0000..U+001F).
        ControlByte {
            /// Offset of the control byte.
            at: usize,
        },
        /// A closing brace or bracket has no matching opener.
        Unbalanced {
            /// Offset of the unmatched closer.
            at: usize,
        },
        /// A comma appears where a value or member must start, or a closer
        /// follows a comma or colon.
        EmptyMember {
            /// Offset of the offending byte.
            at: usize,
        },
    }

    /// Scans JSON string literals in `body`.
    ///
    /// The scanner tracks `{` and `[` depth outside strings, validates escape
    /// sequences, and reports whether each string is an object key. It ignores
    /// whitespace. It is not a JSON parser: numbers, literals, and member
    /// separators are not validated.
    #[derive(Clone, Copy, Debug)]
    pub struct Strings<'a> {
        body: &'a [u8],
        pos: usize,
        depth: u16,
        last: Option<u8>,
        error: Option<Error>,
    }

    /// Starts a scan over `body`.
    pub fn iter(body: &[u8]) -> Strings<'_> {
        Strings {
            body,
            pos: 0,
            depth: 0,
            last: None,
            error: None,
        }
    }

    impl<'a> Strings<'a> {
        /// Returns the first scanner error, if any.
        pub const fn error(&self) -> Option<Error> {
            self.error
        }

        /// Consumes the rest of the body and validates the final structure.
        ///
        /// Returns an error for an unterminated or malformed string, an
        /// unmatched closer, an empty member, or a non-zero final depth.
        pub fn finish(mut self) -> Result<(), Error> {
            while self.next().is_some() {}
            match self.error {
                Some(error) => Err(error),
                None if self.depth != 0 => Err(Error::Unbalanced {
                    at: self.body.len(),
                }),
                None => Ok(()),
            }
        }

        fn fail(&mut self, error: Error) -> Option<Str> {
            self.error = Some(error);
            None
        }

        fn scan_string(&mut self) -> Option<Str> {
            let quote = self.pos;
            self.pos += 1;
            let start = self.pos;
            loop {
                let Some(&byte) = self.body.get(self.pos) else {
                    return self.fail(Error::UnterminatedString { at: quote });
                };
                match byte {
                    b'"' => {
                        let end = self.pos;
                        self.pos += 1;
                        self.last = Some(b'"');
                        let is_key = self.key_ahead();
                        return Some(Str {
                            start,
                            end,
                            is_key,
                            depth: self.depth,
                        });
                    }
                    b'\\' => {
                        let escape = self.pos;
                        self.pos += 1;
                        let Some(&kind) = self.body.get(self.pos) else {
                            return self.fail(Error::UnterminatedString { at: quote });
                        };
                        match kind {
                            b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => {
                                self.pos += 1;
                            }
                            b'u' => {
                                self.pos += 1;
                                for _ in 0..4 {
                                    let Some(&digit) = self.body.get(self.pos) else {
                                        return self.fail(Error::BadEscape { at: escape });
                                    };
                                    if !digit.is_ascii_hexdigit() {
                                        return self.fail(Error::BadEscape { at: escape });
                                    }
                                    self.pos += 1;
                                }
                            }
                            _ => return self.fail(Error::BadEscape { at: escape }),
                        }
                    }
                    0x00..=0x1f => {
                        return self.fail(Error::ControlByte { at: self.pos });
                    }
                    _ => self.pos += 1,
                }
            }
        }

        fn key_ahead(&self) -> bool {
            let mut i = self.pos;
            while let Some(&byte) = self.body.get(i) {
                match byte {
                    b' ' | b'\t' | b'\r' | b'\n' => i += 1,
                    _ => return byte == b':',
                }
            }
            false
        }
    }

    impl Iterator for Strings<'_> {
        type Item = Str;

        fn next(&mut self) -> Option<Self::Item> {
            if self.error.is_some() {
                return None;
            }
            while let Some(&byte) = self.body.get(self.pos) {
                match byte {
                    b'"' => return self.scan_string(),
                    b'{' | b'[' => {
                        let Some(depth) = self.depth.checked_add(1) else {
                            return self.fail(Error::Unbalanced { at: self.pos });
                        };
                        self.depth = depth;
                        self.last = Some(byte);
                        self.pos += 1;
                    }
                    b'}' | b']' => {
                        if self.depth == 0 {
                            return self.fail(Error::Unbalanced { at: self.pos });
                        }
                        if matches!(self.last, Some(b',') | Some(b':')) {
                            return self.fail(Error::EmptyMember { at: self.pos });
                        }
                        self.depth -= 1;
                        self.last = Some(byte);
                        self.pos += 1;
                    }
                    b',' => {
                        if matches!(self.last, Some(b',') | Some(b'{') | Some(b'[') | Some(b':')) {
                            return self.fail(Error::EmptyMember { at: self.pos });
                        }
                        self.last = Some(byte);
                        self.pos += 1;
                    }
                    b' ' | b'\t' | b'\r' | b'\n' => self.pos += 1,
                    _ => {
                        self.last = Some(byte);
                        self.pos += 1;
                    }
                }
            }
            None
        }
    }

    #[cfg(test)]
    mod tests {
        use super::*;

        fn spans(body: &[u8]) -> ([Str; 8], usize) {
            let mut found = [Str {
                start: 0,
                end: 0,
                is_key: false,
                depth: 0,
            }; 8];
            let mut count = 0;
            let mut scan = iter(body);
            while let Some(item) = scan.next() {
                found[count] = item;
                count += 1;
            }
            assert!(
                scan.finish().is_ok(),
                "body: {:?}",
                core::str::from_utf8(body)
            );
            (found, count)
        }

        #[test]
        fn yields_keys_and_values_with_depth() {
            let body = br#"{"a":"b","nested":{"c":["d"]}}"#;
            let (found, count) = spans(body);
            assert_eq!(count, 5);
            assert_eq!(
                (found[0].start, found[0].end, found[0].is_key),
                (2, 3, true)
            );
            assert_eq!(
                (found[1].start, found[1].end, found[1].is_key),
                (6, 7, false)
            );
            assert_eq!(
                (found[2].start, found[2].end, found[2].is_key),
                (10, 16, true)
            );
            assert_eq!(
                (found[3].start, found[3].end, found[3].is_key),
                (20, 21, true)
            );
            assert_eq!(
                (found[4].start, found[4].end, found[4].is_key),
                (25, 26, false)
            );
            assert_eq!(found[0].depth, 1);
            assert_eq!(found[1].depth, 1);
            assert_eq!(found[2].depth, 1);
            assert_eq!(found[3].depth, 2);
            assert_eq!(found[4].depth, 3);
        }

        #[test]
        fn handles_escapes_without_ending_the_string() {
            let body = br#"{"a":"x\"y\\z\u0041","b":"c"}"#;
            let (found, count) = spans(body);
            assert_eq!(count, 4);
            assert_eq!(found[1].content(body), br#"x\"y\\z\u0041"#);
            assert_eq!(found[3].content(body), b"c");
        }

        #[test]
        fn key_lookahead_skips_whitespace() {
            let body = br#"{"a"  :  "b"}"#;
            let (found, count) = spans(body);
            assert_eq!(count, 2);
            assert!(found[0].is_key);
            assert!(!found[1].is_key);
        }

        #[test]
        fn rejects_malformed_strings_and_containers() {
            for body in [
                &br#"{"a":"#[..],
                br#"{"a":"b}"#,
                br#"{"a":"\q"}"#,
                br#"{"a":"\u00zz"}"#,
                br#"{"a":"x
y"}"#,
                br#"{"a":"b",}"#,
                br#"{"a":}"#,
                br#"{"a":"b""#,
            ] {
                assert!(iter(body).finish().is_err(), "accepted {:?}", body);
            }
        }
    }
}
