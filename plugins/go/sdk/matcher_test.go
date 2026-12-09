package wg

import "testing"

var testMatcher = NewMatcher([]byte("secret"), []byte("token"), []byte("api_key"))

func TestMatcherFindsAtEveryBoundary(t *testing.T) {
	found, ok := testMatcher.Find([]byte("token"))
	if !ok || found.Start != 0 || found.End != 5 {
		t.Fatalf("token = (%+v, %v)", found, ok)
	}
	found, ok = testMatcher.Find([]byte("a token"))
	if !ok || found.Start != 2 || found.End != 7 {
		t.Fatalf("a token = (%+v, %v)", found, ok)
	}
	if found, _ := testMatcher.Find([]byte("secret")); found.Pattern != 0 {
		t.Fatalf("secret pattern = %d", found.Pattern)
	}
	if _, ok := testMatcher.Find([]byte("secre")); ok {
		t.Fatal("partial secret matched")
	}
	if !testMatcher.IsMatch([]byte("tokenizer")) {
		t.Fatal("tokenizer did not match")
	}
	if testMatcher.IsMatch(nil) {
		t.Fatal("empty haystack matched")
	}
	if _, ok := testMatcher.FindFrom([]byte("token"), 1); ok {
		t.Fatal("find_from past the match matched")
	}
}

func TestMatcherEarliestStartAndPatternOrder(t *testing.T) {
	matcher := NewMatcher([]byte("abcd"), []byte("abc"))
	found, ok := matcher.Find([]byte("zabcd"))
	if !ok || found.Pattern != 0 || found.Start != 1 || found.End != 5 {
		t.Fatalf("zabcd = (%+v, %v)", found, ok)
	}
	found, ok = matcher.Find([]byte("zabc"))
	if !ok || found.Pattern != 1 || found.Start != 1 || found.End != 4 {
		t.Fatalf("zabc = (%+v, %v)", found, ok)
	}
}

func TestMatcherIteratesNonOverlapping(t *testing.T) {
	var got []Match
	testMatcher.Matches([]byte("token-and-secret"), func(match Match) bool {
		got = append(got, match)
		return true
	})
	if len(got) != 2 || got[0].Start != 0 || got[0].End != 5 || got[1].Start != 10 || got[1].End != 16 {
		t.Fatalf("matches = %+v", got)
	}
}

func TestMatcherCaseInsensitive(t *testing.T) {
	if !testMatcher.IsMatchCI([]byte("ToKeN")) || !testMatcher.IsMatchCI([]byte("API_KEY")) {
		t.Fatal("case-insensitive match missed")
	}
	if testMatcher.IsMatchCI([]byte("toke")) {
		t.Fatal("partial pattern matched")
	}
	if testMatcher.IsMatchCI([]byte("t\u00f6ken")) {
		t.Fatal("non-ASCII folding matched")
	}
}

func TestMatcherExactIsNotSubstring(t *testing.T) {
	if !testMatcher.IsExactCI([]byte("ToKeN")) || !testMatcher.IsExact([]byte("token")) {
		t.Fatal("exact match missed")
	}
	if testMatcher.IsExactCI([]byte("mytoken")) || testMatcher.IsExact([]byte("Token")) {
		t.Fatal("exact match accepted a different byte string")
	}
}

func TestMatcherIgnoresEmptyPatterns(t *testing.T) {
	matcher := NewMatcher([]byte(""), []byte("x"))
	count := 0
	matcher.Matches([]byte("xx"), func(Match) bool {
		count++
		return true
	})
	if count != 2 {
		t.Fatalf("count = %d", count)
	}
	if matcher.IsMatch(nil) {
		t.Fatal("empty pattern matched an empty haystack")
	}
}
