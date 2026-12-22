package tpl

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
)

// HTML is a trusted HTML fragment safe to emit in HTML text position.
// Like html/template.HTML, it must leave the HTML parser in text state
// (no unclosed tags, comments, <textarea>, <script>, etc.).
type HTML string

// HTMLBytes is a trusted HTML fragment backed by []byte, safe to emit in
// HTML text position without converting to string.
type HTMLBytes []byte

// Scratch is a reusable byte buffer passed as the first argument to zero-alloc
// appender helpers (e.g. func formatDate(dst tpl.Scratch, ts int64) []byte).
// Helpers must not retain dst after returning.
type Scratch []byte

// JSON is a valid, script-safe JSON value ready to emit inside
// <script type="application/json"> or <script type="application/ld+json">.
// The zero value renders as "null".
type JSON struct {
	raw []byte
}

// ErrInvalidJSON is returned by RawJSON when the input is not valid JSON.
var ErrInvalidJSON = errors.New("tpl: invalid JSON")

// ErrNilWriter is returned when a nil io.Writer is passed to AcquireStream,
// WriteStream, or Writer.WriteTo.
var ErrNilWriter = errors.New("tpl: nil io.Writer")

// IsZero reports whether j is the zero JSON value (which renders as "null").
func (j JSON) IsZero() bool {
	return len(j.raw) == 0
}

// MarshalJSON serializes v using encoding/json and ensures the bytes are safe
// inside an HTML <script type="application/json"> block.
func MarshalJSON(v any) (JSON, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return JSON{}, err
	}
	return JSON{raw: escapeJSONScriptBytes(b, false)}, nil
}

// RawJSON validates pre-serialized JSON bytes (for example from encoding/json/v2),
// escapes any HTML-script-unsafe characters (<, >, &, U+2028, U+2029), and returns
// an isolated copy stored in JSON.
func RawJSON(b []byte) (JSON, error) {
	if !json.Valid(b) {
		return JSON{}, ErrInvalidJSON
	}
	return JSON{raw: escapeJSONScriptBytes(b, true)}, nil
}

func escapeJSONScriptBytes(b []byte, cloneIfClean bool) []byte {
	if !needsJSONScriptEscape(b) {
		if cloneIfClean {
			return slices.Clone(b)
		}
		return b
	}
	var buf bytes.Buffer
	buf.Grow(len(b) + 16)
	json.HTMLEscape(&buf, b)
	return buf.Bytes()
}

func needsJSONScriptEscape(b []byte) bool {
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '<', '>', '&':
			return true
		case 0xe2:
			if i+2 < len(b) && b[i+1] == 0x80 && (b[i+2] == 0xa8 || b[i+2] == 0xa9) {
				return true
			}
		}
	}
	return false
}
