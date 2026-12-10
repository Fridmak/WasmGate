package wg

// Match is one occurrence returned by a Matcher.
type Match struct {
	// Pattern is the index of the matched pattern in NewMatcher's slice.
	Pattern int
	// Start is the inclusive start offset in the haystack.
	Start int
	// End is the exclusive end offset in the haystack.
	End int
}

// Len returns the matched length in bytes.
func (m Match) Len() int { return m.End - m.Start }

// IsEmpty reports a zero-length match.
func (m Match) IsEmpty() bool { return m.Start == m.End }

// Span returns the match as start and end offsets.
func (m Match) Span() (start, end int) { return m.Start, m.End }

// Bytes returns the matched bytes. It returns nil when the span is outside
// haystack, so a caller that passes the wrong haystack cannot panic.
func (m Match) Bytes(haystack []byte) []byte {
	if m.Start < 0 || m.End < m.Start || m.End > len(haystack) {
		return nil
	}
	return haystack[m.Start:m.End]
}

// Matcher is a set of byte patterns searched without allocation.
//
// The first-byte bitmap skips positions that cannot start any pattern. A match
// is reported at the earliest offset; among patterns that start at the same
// offset, the one with the lowest index wins. Empty patterns are ignored: they
// would match at every offset and make iteration unbounded.
type Matcher struct {
	patterns [][]byte
	first    [4]uint64
}

// NewMatcher builds a matcher over patterns. The slice is retained, so the
// caller must not modify it while the matcher is in use.
func NewMatcher(patterns ...[]byte) Matcher {
	var m Matcher
	m.patterns = patterns
	for _, pattern := range patterns {
		if len(pattern) == 0 {
			continue
		}
		first := pattern[0]
		m.first[first>>6] |= 1 << (first & 63)
	}
	return m
}

// Patterns returns the patterns the matcher was built from.
func (m *Matcher) Patterns() [][]byte { return m.patterns }

// Find returns the earliest match.
func (m *Matcher) Find(haystack []byte) (Match, bool) {
	return m.FindFrom(haystack, 0)
}

// FindFrom returns the earliest match at or after from. It returns false when
// from is outside the haystack.
func (m *Matcher) FindFrom(haystack []byte, from int) (Match, bool) {
	if from < 0 || from > len(haystack) {
		return Match{}, false
	}
	for i := from; i < len(haystack); i++ {
		byteAt := haystack[i]
		if m.first[byteAt>>6]&(1<<(byteAt&63)) == 0 {
			continue
		}
		for pattern, needle := range m.patterns {
			if len(needle) == 0 || !startsWith(haystack[i:], needle) {
				continue
			}
			return Match{Pattern: pattern, Start: i, End: i + len(needle)}, true
		}
	}
	return Match{}, false
}

// IsMatch reports whether any pattern occurs in haystack.
func (m *Matcher) IsMatch(haystack []byte) bool {
	_, ok := m.Find(haystack)
	return ok
}

// FindCIFrom returns the earliest case-insensitive match at or after from.
// ASCII case folding is used, matching the ABI header-name comparison.
func (m *Matcher) FindCIFrom(haystack []byte, from int) (Match, bool) {
	if from < 0 || from > len(haystack) {
		return Match{}, false
	}
	for i := from; i < len(haystack); i++ {
		for pattern, needle := range m.patterns {
			if len(needle) == 0 {
				continue
			}
			if i+len(needle) > len(haystack) {
				continue
			}
			if equalFoldASCII(haystack[i:i+len(needle)], needle) {
				return Match{Pattern: pattern, Start: i, End: i + len(needle)}, true
			}
		}
	}
	return Match{}, false
}

// IsMatchCI reports whether any pattern occurs in haystack, ignoring ASCII
// case.
func (m *Matcher) IsMatchCI(haystack []byte) bool {
	_, ok := m.FindCIFrom(haystack, 0)
	return ok
}

// IsExact reports whether haystack equals one of the patterns exactly.
func (m *Matcher) IsExact(haystack []byte) bool {
	for _, pattern := range m.patterns {
		if equalBytes(pattern, haystack) {
			return true
		}
	}
	return false
}

// IsExactCI reports whether haystack equals one of the patterns exactly,
// ignoring ASCII case.
func (m *Matcher) IsExactCI(haystack []byte) bool {
	for _, pattern := range m.patterns {
		if equalFoldASCII(pattern, haystack) {
			return true
		}
	}
	return false
}

// Matches calls fn for every non-overlapping match in order until fn returns
// false. After a match the cursor moves to its end, so a longer pattern that
// contains a shorter one is reported once.
func (m *Matcher) Matches(haystack []byte, fn func(Match) bool) {
	if fn == nil {
		return
	}
	pos := 0
	for pos <= len(haystack) {
		found, ok := m.FindFrom(haystack, pos)
		if !ok {
			return
		}
		if !fn(found) {
			return
		}
		if found.IsEmpty() {
			return
		}
		pos = found.End
	}
}
