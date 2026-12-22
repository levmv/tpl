package tpl

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestJSONZeroAndNil(t *testing.T) {
	var j JSON
	if !j.IsZero() {
		t.Fatal("zero JSON.IsZero() = false")
	}

	var w Writer
	w.JSON(j)
	if got := w.String(); got != "null" {
		t.Fatalf("JSON(zero) = %q, want null", got)
	}

	w.Reset()
	w.JSONPtr(nil)
	if got := w.String(); got != "null" {
		t.Fatalf("JSONPtr(nil) = %q, want null", got)
	}

	w.Reset()
	w.JSONPtr(&j)
	if got := w.String(); got != "null" {
		t.Fatalf("JSONPtr(&zero) = %q, want null", got)
	}
}

func TestMarshalJSONEscapesScriptHazards(t *testing.T) {
	payload := map[string]string{
		"html": "</script><script>alert(1)&\"'</script>",
		"sep":  "a\u2028b\u2029c",
	}
	j, err := MarshalJSON(payload)
	if err != nil {
		t.Fatalf("MarshalJSON() = %v", err)
	}
	if j.IsZero() {
		t.Fatal("IsZero() = true")
	}

	var w Writer
	w.JSON(j)
	got := w.String()
	for _, forbidden := range []string{"<", ">", "&", "\u2028", "\u2029"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("MarshalJSON output contains unescaped %q: %s", forbidden, got)
		}
	}

	var decoded map[string]string
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, got)
	}
	if decoded["html"] != payload["html"] || decoded["sep"] != payload["sep"] {
		t.Fatalf("round-trip mismatch: got %#v, want %#v", decoded, payload)
	}
}

func TestMarshalJSONError(t *testing.T) {
	if _, err := MarshalJSON(func() {}); err == nil {
		t.Fatal("expected error marshaling func")
	}
}

func TestRawJSONValidationEscapingAndIsolation(t *testing.T) {
	for _, bad := range []string{"", "   ", "{bad", `{"a":1} trailing`} {
		if _, err := RawJSON([]byte(bad)); !errors.Is(err, ErrInvalidJSON) {
			t.Fatalf("RawJSON(%q) err = %v, want ErrInvalidJSON", bad, err)
		}
	}

	// Clean JSON: must clone so caller mutation cannot corrupt tpl.JSON.
	clean := []byte(`{"ok":true,"n":42}`)
	j, err := RawJSON(clean)
	if err != nil {
		t.Fatalf("RawJSON(clean) = %v", err)
	}
	clean[2] = 'X'
	var w Writer
	w.JSON(j)
	if got, want := w.String(), `{"ok":true,"n":42}`; got != want {
		t.Fatalf("caller mutation leaked: got %q, want %q", got, want)
	}

	// Pre-serialized JSON containing unescaped script hazards (e.g. from json/v2).
	raw := []byte("{\"s\":\"</script>&\u2028\u2029\"}")
	j2, err := RawJSON(raw)
	if err != nil {
		t.Fatalf("RawJSON(raw) = %v", err)
	}
	w.Reset()
	w.JSONPtr(&j2)
	got := w.String()
	for _, forbidden := range []string{"<", ">", "&", "\u2028", "\u2029"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("RawJSON output contains unescaped %q: %s", forbidden, got)
		}
	}
	var decoded struct {
		S string `json:"s"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("RawJSON output invalid JSON: %v\n%s", err, got)
	}
	if decoded.S != "</script>&\u2028\u2029" {
		t.Fatalf("round-trip S = %q", decoded.S)
	}
}
