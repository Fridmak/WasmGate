//! Allocation-free multi-pattern substring search.
//!
//! [`Matcher`] scans a byte slice once and returns the earliest match, breaking
//! ties by pattern order. [`Matcher::matches`] iterates non-overlapping
//! occurrences. Empty patterns are ignored: they would match at every offset
//! and make iteration unbounded.

use core::ops::Range;

/// One occurrence returned by a [`Matcher`].
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct Match {
    /// Index of the matched pattern in [`Matcher::new`]'s slice.
    pub pattern: usize,
    /// Inclusive start offset in the haystack.
    pub start: usize,
    /// Exclusive end offset in the haystack.
    pub end: usize,
}

impl Match {
    /// Returns the matched length in bytes.
    pub const fn len(self) -> usize {
        self.end - self.start
    }

    /// Returns `true` when the match is empty.
    pub const fn is_empty(self) -> bool {
        self.start == self.end
    }

    /// Returns the match as a range.
    pub const fn span(self) -> Range<usize> {
        self.start..self.end
    }

    /// Returns the matched bytes from `haystack`.
    ///
    /// The caller must pass the haystack the match was produced from;
    /// otherwise this panics.
    pub fn bytes<'a>(self, haystack: &'a [u8]) -> &'a [u8] {
        &haystack[self.start..self.end]
    }
}

/// A set of byte patterns searched without allocation.
///
/// The first-byte bitmap skips positions that cannot start any pattern. A match
/// is reported at the earliest offset; among patterns that start at the same
/// offset, the one with the lowest index wins.
#[derive(Clone, Copy, Debug)]
pub struct Matcher<'p> {
    patterns: &'p [&'p [u8]],
    first: [u64; 4],
}

impl<'p> Matcher<'p> {
    /// Builds a matcher over `patterns`.
    ///
    /// Empty patterns are ignored. The slice is borrowed for the lifetime of
    /// the matcher, so it can be a `const` item.
    pub const fn new(patterns: &'p [&'p [u8]]) -> Self {
        let mut first = [0u64; 4];
        let mut i = 0;
        while i < patterns.len() {
            let pattern = patterns[i];
            if !pattern.is_empty() {
                let byte = pattern[0] as usize;
                first[byte / 64] |= 1 << (byte % 64);
            }
            i += 1;
        }
        Self { patterns, first }
    }

    /// Returns the patterns this matcher was built from.
    pub const fn patterns(&self) -> &'p [&'p [u8]] {
        self.patterns
    }

    /// Returns the earliest match at or after `from`, or `None`.
    ///
    /// Returns `None` when `from > haystack.len()`.
    pub fn find_from(&self, haystack: &[u8], from: usize) -> Option<Match> {
        if from > haystack.len() {
            return None;
        }
        let mut i = from;
        while i < haystack.len() {
            let byte = haystack[i] as usize;
            if self.first[byte / 64] & (1 << (byte % 64)) == 0 {
                i += 1;
                continue;
            }
            for (pattern, needle) in self.patterns.iter().enumerate() {
                if !needle.is_empty() && haystack[i..].starts_with(needle) {
                    return Some(Match {
                        pattern,
                        start: i,
                        end: i + needle.len(),
                    });
                }
            }
            i += 1;
        }
        None
    }

    /// Returns the earliest match, or `None`.
    pub fn find(&self, haystack: &[u8]) -> Option<Match> {
        self.find_from(haystack, 0)
    }

    /// Returns `true` when any pattern occurs in `haystack`.
    pub fn is_match(&self, haystack: &[u8]) -> bool {
        self.find(haystack).is_some()
    }

    /// Returns the earliest case-insensitive match at or after `from`.
    ///
    /// ASCII case folding is used, matching the ABI header-name comparison.
    pub fn find_ci_from(&self, haystack: &[u8], from: usize) -> Option<Match> {
        if from > haystack.len() {
            return None;
        }
        let mut i = from;
        while i < haystack.len() {
            for (pattern, needle) in self.patterns.iter().enumerate() {
                if needle.is_empty() {
                    continue;
                }
                let Some(candidate) = haystack.get(i..i + needle.len()) else {
                    continue;
                };
                if wg_common::eq_ci(candidate, needle) {
                    return Some(Match {
                        pattern,
                        start: i,
                        end: i + needle.len(),
                    });
                }
            }
            i += 1;
        }
        None
    }

    /// Returns `true` when any pattern occurs in `haystack`, ignoring ASCII
    /// case.
    pub fn is_match_ci(&self, haystack: &[u8]) -> bool {
        self.find_ci_from(haystack, 0).is_some()
    }

    /// Returns `true` when `haystack` equals one of the patterns exactly.
    pub fn is_exact(&self, haystack: &[u8]) -> bool {
        self.patterns.iter().any(|pattern| *pattern == haystack)
    }

    /// Returns `true` when `haystack` equals one of the patterns exactly,
    /// ignoring ASCII case.
    pub fn is_exact_ci(&self, haystack: &[u8]) -> bool {
        self.patterns
            .iter()
            .any(|pattern| wg_common::eq_ci(haystack, pattern))
    }

    /// Iterates non-overlapping matches in order.
    ///
    /// After a match the cursor moves to its end, so a longer pattern that
    /// contains a shorter one is reported once.
    pub fn matches<'a>(&'a self, haystack: &'a [u8]) -> Matches<'a, 'p> {
        Matches {
            matcher: self,
            haystack,
            pos: 0,
            done: false,
        }
    }
}

/// Iterator returned by [`Matcher::matches`].
#[derive(Clone, Copy, Debug)]
pub struct Matches<'a, 'p> {
    matcher: &'a Matcher<'p>,
    haystack: &'a [u8],
    pos: usize,
    done: bool,
}

impl Iterator for Matches<'_, '_> {
    type Item = Match;

    fn next(&mut self) -> Option<Self::Item> {
        if self.done {
            return None;
        }
        let found = self.matcher.find_from(self.haystack, self.pos)?;
        self.pos = found.end;
        if found.is_empty() {
            self.done = true;
        }
        Some(found)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const NEEDLES: &[&[u8]] = &[b"secret", b"token", b"api_key"];
    const MATCHER: Matcher<'static> = Matcher::new(NEEDLES);

    #[test]
    fn finds_at_every_boundary() {
        assert_eq!(MATCHER.find(b"token").unwrap().start, 0);
        assert_eq!(MATCHER.find(b"a token").unwrap().start, 2);
        assert_eq!(MATCHER.find(b"a token").unwrap().end, 7);
        assert_eq!(MATCHER.find(b"secret").unwrap().pattern, 0);
        assert!(MATCHER.find(b"secre").is_none());
        assert!(MATCHER.find(b"tokenizer").is_some());
        assert!(MATCHER.find(b"").is_none());
        assert!(MATCHER.find_from(b"token", 1).is_none());
        assert!(MATCHER.find_from(b"token", 2).is_none());
    }

    #[test]
    fn earliest_start_wins_and_ties_use_pattern_order() {
        let matcher = Matcher::new(&[b"abcd", b"abc"]);
        // Both patterns start at offset 1; the lower pattern index wins.
        let found = matcher.find(b"zabcd").unwrap();
        assert_eq!((found.pattern, found.start, found.end), (0, 1, 5));
        // Only the shorter pattern fits the remaining haystack.
        let found = matcher.find(b"zabc").unwrap();
        assert_eq!((found.pattern, found.start, found.end), (1, 1, 4));
    }

    #[test]
    fn iterates_non_overlapping_matches() {
        let found: [Match; 2] = {
            let mut iter = MATCHER.matches(b"token-and-secret");
            [iter.next().unwrap(), iter.next().unwrap()]
        };
        assert_eq!(found[0].span(), 0..5);
        assert_eq!(found[1].span(), 10..16);
        assert_eq!(MATCHER.matches(b"token").count(), 1);
    }

    #[test]
    fn case_insensitive_matching_folds_ascii_only() {
        assert!(MATCHER.is_match_ci(b"ToKeN"));
        assert!(MATCHER.is_match_ci(b"API_KEY"));
        assert!(!MATCHER.is_match_ci(b"toke"));
        assert!(!MATCHER.is_match_ci("t\u{00f6}ken".as_bytes()));
    }

    #[test]
    fn exact_matching_is_not_substring_matching() {
        assert!(MATCHER.is_exact_ci(b"ToKeN"));
        assert!(MATCHER.is_exact(b"token"));
        assert!(!MATCHER.is_exact_ci(b"mytoken"));
        assert!(!MATCHER.is_exact(b"Token"));
        assert!(!MATCHER.is_exact(b"tokenizer"));
    }

    #[test]
    fn empty_patterns_are_ignored() {
        let matcher = Matcher::new(&[b"", b"x"]);
        assert_eq!(matcher.matches(b"xx").count(), 2);
        assert!(matcher.find(b"").is_none());
    }
}
