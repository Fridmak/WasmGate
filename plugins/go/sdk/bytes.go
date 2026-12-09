package wg

// equalBytes reports byte equality without importing bytes.
func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// equalFoldASCII compares two byte strings with ASCII case folding.
func equalFoldASCII(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

// startsWith reports whether hay begins with prefix.
func startsWith(hay, prefix []byte) bool {
	if len(prefix) > len(hay) {
		return false
	}
	return equalBytes(hay[:len(prefix)], prefix)
}

// lowerASCII folds one ASCII uppercase byte. Non-ASCII bytes are unchanged,
// matching the ABI header-name comparison.
func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
