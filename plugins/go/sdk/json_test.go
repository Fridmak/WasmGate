package wg

import "testing"

func TestJSONStringsYieldsKeysAndValues(t *testing.T) {
	body := []byte(`{"a":"b","nested":{"c":["d"]}}`)
	var found []JSONString
	scan := ScanJSON(body)
	for scan.Next() {
		found = append(found, scan.Str())
	}
	if err := scan.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if len(found) != 5 {
		t.Fatalf("count = %d", len(found))
	}
	if found[0].Start != 2 || found[0].End != 3 || !found[0].IsKey {
		t.Fatalf("first = %+v", found[0])
	}
	if found[1].Start != 6 || found[1].End != 7 || found[1].IsKey {
		t.Fatalf("second = %+v", found[1])
	}
	if found[3].Depth != 2 || found[4].Depth != 3 {
		t.Fatalf("depths = %d and %d", found[3].Depth, found[4].Depth)
	}
}

func TestJSONStringsHandlesEscapes(t *testing.T) {
	body := []byte(`{"a":"x\"y\\z\u0041","b":"c"}`)
	var found []JSONString
	scan := ScanJSON(body)
	for scan.Next() {
		found = append(found, scan.Str())
	}
	if err := scan.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if len(found) != 4 {
		t.Fatalf("count = %d", len(found))
	}
	if got := string(found[1].Content(body)); got != `x\"y\\z\u0041` {
		t.Fatalf("escaped content = %q", got)
	}
	if got := string(found[3].Content(body)); got != "c" {
		t.Fatalf("plain content = %q", got)
	}
}

func TestJSONStringsKeyLookaheadSkipsWhitespace(t *testing.T) {
	body := []byte(`{"a"  :  "b"}`)
	scan := ScanJSON(body)
	if !scan.Next() {
		t.Fatal("no first string")
	}
	if !scan.Str().IsKey {
		t.Fatal("key not recognized across whitespace")
	}
	if !scan.Next() {
		t.Fatal("no second string")
	}
	if scan.Str().IsKey {
		t.Fatal("value marked as key")
	}
}

func TestJSONStringsRejectsMalformed(t *testing.T) {
	for _, body := range [][]byte{
		[]byte(`{"a":"`),
		[]byte(`{"a":"b}`),
		[]byte(`{"a":"\q"}`),
		[]byte(`{"a":"\u00zz"}`),
		[]byte("{\"a\":\"x\ny\"}"),
		[]byte(`{"a":"b",}`),
		[]byte(`{"a":}`),
		[]byte(`{"a":"b"`),
	} {
		scan := ScanJSON(body)
		if err := scan.Finish(); err == nil {
			t.Fatalf("accepted %q", body)
		}
	}
}

func TestJSONStringsErrorCarriesPosition(t *testing.T) {
	scan := ScanJSON([]byte(`{"a":"\q"}`))
	if err := scan.Finish(); err == nil {
		t.Fatal("bad escape accepted")
	} else if jsonErr, ok := err.(JSONError); !ok || jsonErr.Code != JSONBadEscape {
		t.Fatalf("error = %#v", err)
	}
}
