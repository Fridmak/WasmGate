package wg

// JSONString is one JSON string literal.
//
// Start and End span the raw content between the quotes. Escapes are left in
// place: "a\"b" yields the four bytes a\", b and the span covers all of them,
// so rewriting the span preserves the JSON length.
type JSONString struct {
	// Start is the inclusive start of the content, after the opening quote.
	Start int
	// End is the exclusive end of the content, before the closing quote.
	End int
	// IsKey reports that the next significant byte after the quote is ':'.
	IsKey bool
	// Depth is the container depth at the string. The outermost object or
	// array is depth 1.
	Depth uint16
}

// Span returns the content span.
func (s JSONString) Span() (start, end int) { return s.Start, s.End }

// Content returns the raw content bytes from body. It returns nil when the
// span is outside body.
func (s JSONString) Content(body []byte) []byte {
	if s.Start < 0 || s.End < s.Start || s.End > len(body) {
		return nil
	}
	return body[s.Start:s.End]
}

// JSONErrorCode classifies a structural JSON scanning failure.
type JSONErrorCode uint8

const (
	// JSONUnterminatedString means a string is not closed before the end.
	JSONUnterminatedString JSONErrorCode = iota + 1
	// JSONBadEscape means a backslash is followed by an invalid escape.
	JSONBadEscape
	// JSONControlByte means a string contains a raw control byte.
	JSONControlByte
	// JSONUnbalanced means a closer has no opener or the depth is nonzero at
	// the end.
	JSONUnbalanced
	// JSONEmptyMember means a comma appears where a value must start, or a
	// closer follows a comma or colon.
	JSONEmptyMember
)

// JSONError is a structural failure found while scanning JSON strings.
type JSONError struct {
	// Code classifies the failure.
	Code JSONErrorCode
	// At is the offset of the offending byte.
	At int
}

// Error implements error.
func (e JSONError) Error() string {
	switch e.Code {
	case JSONUnterminatedString:
		return "wg: unterminated JSON string"
	case JSONBadEscape:
		return "wg: invalid JSON escape"
	case JSONControlByte:
		return "wg: raw control byte in JSON string"
	case JSONUnbalanced:
		return "wg: unbalanced JSON container"
	case JSONEmptyMember:
		return "wg: empty JSON member"
	default:
		return "wg: unknown JSON error"
	}
}

// JSONStrings scans JSON string literals in a byte slice.
//
// It is a byte scanner, not a full parser: it recognizes string literals,
// their escapes and the container depth around them. Numbers, literals and
// member separators are not validated. A policy that needs a stricter gate
// combines Finish with its own checks.
type JSONStrings struct {
	body     []byte
	pos      int
	depth    uint16
	last     byte
	lastSet  bool
	err      JSONError
	failed   bool
	current  JSONString
	hasValue bool
}

// ScanJSON starts a scan over body.
func ScanJSON(body []byte) JSONStrings {
	return JSONStrings{body: body}
}

// Next advances to the next string literal and reports whether one was found.
func (j *JSONStrings) Next() bool {
	if j.failed {
		return false
	}
	j.hasValue = false
	for j.pos < len(j.body) {
		byteAt := j.body[j.pos]
		switch byteAt {
		case '"':
			value, ok := j.scanString()
			if !ok {
				return false
			}
			j.current = value
			j.hasValue = true
			return true
		case '{', '[':
			if j.depth == ^uint16(0) {
				j.fail(JSONUnbalanced, j.pos)
				return false
			}
			j.depth++
			j.mark(byteAt)
			j.pos++
		case '}', ']':
			if j.depth == 0 {
				j.fail(JSONUnbalanced, j.pos)
				return false
			}
			if j.lastSet && (j.last == ',' || j.last == ':') {
				j.fail(JSONEmptyMember, j.pos)
				return false
			}
			j.depth--
			j.mark(byteAt)
			j.pos++
		case ',':
			if j.lastSet && (j.last == ',' || j.last == '{' || j.last == '[' || j.last == ':') {
				j.fail(JSONEmptyMember, j.pos)
				return false
			}
			j.mark(byteAt)
			j.pos++
		case ' ', '\t', '\r', '\n':
			j.pos++
		default:
			j.mark(byteAt)
			j.pos++
		}
	}
	return false
}

// Str returns the current string literal. It is valid after Next returned
// true.
func (j *JSONStrings) Str() JSONString { return j.current }

// Err returns the first scanner error, if any.
func (j *JSONStrings) Err() error {
	if !j.failed {
		return nil
	}
	return j.err
}

// Finish consumes the rest of the body and validates the final structure.
//
// It returns an error for an unterminated or malformed string, an unmatched
// closer, an empty member, or a non-zero final depth.
func (j *JSONStrings) Finish() error {
	for j.Next() {
	}
	if j.failed {
		return j.err
	}
	if j.depth != 0 {
		return JSONError{Code: JSONUnbalanced, At: len(j.body)}
	}
	return nil
}

func (j *JSONStrings) scanString() (JSONString, bool) {
	quote := j.pos
	j.pos++
	start := j.pos
	for {
		if j.pos >= len(j.body) {
			j.fail(JSONUnterminatedString, quote)
			return JSONString{}, false
		}
		byteAt := j.body[j.pos]
		switch {
		case byteAt == '"':
			end := j.pos
			j.pos++
			j.mark('"')
			return JSONString{Start: start, End: end, IsKey: j.keyAhead(), Depth: j.depth}, true
		case byteAt == '\\':
			escape := j.pos
			j.pos++
			if j.pos >= len(j.body) {
				j.fail(JSONUnterminatedString, quote)
				return JSONString{}, false
			}
			switch j.body[j.pos] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				j.pos++
			case 'u':
				j.pos++
				for i := 0; i < 4; i++ {
					if j.pos >= len(j.body) || !isHexDigit(j.body[j.pos]) {
						j.fail(JSONBadEscape, escape)
						return JSONString{}, false
					}
					j.pos++
				}
			default:
				j.fail(JSONBadEscape, escape)
				return JSONString{}, false
			}
		case byteAt <= 0x1f:
			j.fail(JSONControlByte, j.pos)
			return JSONString{}, false
		default:
			j.pos++
		}
	}
}

// keyAhead reports whether the next significant byte is ':'.
func (j *JSONStrings) keyAhead() bool {
	for i := j.pos; i < len(j.body); i++ {
		switch j.body[i] {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return j.body[i] == ':'
		}
	}
	return false
}

func (j *JSONStrings) mark(byteAt byte) {
	j.last = byteAt
	j.lastSet = true
}

func (j *JSONStrings) fail(code JSONErrorCode, at int) {
	j.err = JSONError{Code: code, At: at}
	j.failed = true
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' ||
		c >= 'a' && c <= 'f' ||
		c >= 'A' && c <= 'F'
}
