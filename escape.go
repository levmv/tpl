package tpl

import (
	"bytes"
	"strings"
	"unsafe"
)

const (
	zgotmplZ               = "#ZgotmplZ"
	htmlIndexByteThreshold = 64
)

// HTML writes s escaped for HTML text content.
func (w *Writer) HTML[S ~string | ~[]byte](s S) {
	if w.err != nil || len(s) == 0 {
		return
	}
	// Single pre-check for long clean strings (avoids O(N^2) rescanning on HTML-heavy text).
	if len(s) >= htmlIndexByteThreshold && !hasHTMLSpecial(s) {
		w.Raw(s)
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		var repl string
		switch s[i] {
		case '&':
			repl = "&amp;"
		case '<':
			repl = "&lt;"
		case '>':
			repl = "&gt;"
		case '"':
			repl = "&#34;"
		case '\'':
			repl = "&#39;"
		default:
			continue
		}
		if start < i {
			w.Raw(s[start:i])
		}
		w.Raw(repl)
		start = i + 1
	}
	if start < len(s) {
		w.Raw(s[start:])
	}
}

func hasHTMLSpecial[S ~string | ~[]byte](s S) bool {
	if unsafe.Sizeof(s) > unsafe.Sizeof("") {
		p := []byte(s)
		return bytes.IndexByte(p, '&') >= 0 ||
			bytes.IndexByte(p, '<') >= 0 ||
			bytes.IndexByte(p, '>') >= 0 ||
			bytes.IndexByte(p, '"') >= 0 ||
			bytes.IndexByte(p, '\'') >= 0
	}
	str := string(s)
	return strings.IndexByte(str, '&') >= 0 ||
		strings.IndexByte(str, '<') >= 0 ||
		strings.IndexByte(str, '>') >= 0 ||
		strings.IndexByte(str, '"') >= 0 ||
		strings.IndexByte(str, '\'') >= 0
}

// Attr writes s escaped for a quoted HTML attribute value.
func (w *Writer) Attr[S ~string | ~[]byte](s S) {
	w.HTML(s)
}

// URLAttr validates the scheme of a complete URL s, normalizes spaces,
// control bytes, non-ASCII bytes, and other unsafe characters (preserving
// valid %XX escapes and using lowercase %xx for newly encoded bytes), and
// escapes it for a quoted HTML attribute value. Leading ASCII whitespace and
// control bytes are trimmed before scheme validation and output. Unsafe
// schemes are replaced with "#ZgotmplZ".
func (w *Writer) URLAttr[S ~string | ~[]byte](s S) {
	if w.err != nil {
		return
	}
	s = trimLeadingASCIIControlAndSpace(s)
	if !safeURL(s) {
		w.Raw(zgotmplZ)
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if urlAttrSafe[c] {
			continue
		}
		if c == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			i += 2
			continue
		}
		if start < i {
			w.Raw(s[start:i])
		}
		if c == '&' {
			w.Raw("&amp;")
		} else {
			w.writeHexEscapeLower(c)
		}
		start = i + 1
	}
	if start < len(s) {
		w.Raw(s[start:])
	}
}

// SrcSetURL validates a single URL candidate inside a srcset attribute before
// a static descriptor (e.g. srcset="{{.URL}} 2x"). Internal commas and existing
// percent-encoding are preserved; empty values, ASCII whitespace, control bytes,
// edge commas, and unsafe schemes are rejected with "#ZgotmplZ".
func (w *Writer) SrcSetURL[S ~string | ~[]byte](s S) {
	if w.err != nil {
		return
	}
	if !safeSrcSetURL(s) {
		w.Raw(zgotmplZ)
		return
	}
	w.Attr(s)
}

// URLPath escapes a single raw path segment with url.PathEscape semantics
// followed by HTML attribute escaping (e.g. "a/b&c" -> "a%2Fb&amp;c").
func (w *Writer) URLPath[S ~string | ~[]byte](s S) {
	if w.err != nil || len(s) == 0 {
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if urlPathSafe[c] {
			continue
		}
		if start < i {
			w.Raw(s[start:i])
		}
		if c == '&' {
			w.Raw("&amp;")
		} else {
			w.writeHexEscape(c)
		}
		start = i + 1
	}
	if start < len(s) {
		w.Raw(s[start:])
	}
}

// URLQuery escapes a single query parameter value with url.QueryEscape semantics.
func (w *Writer) URLQuery[S ~string | ~[]byte](s S) {
	if w.err != nil || len(s) == 0 {
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if urlQuerySafe[c] {
			continue
		}
		if start < i {
			w.Raw(s[start:i])
		}
		if c == ' ' {
			w.writeByte('+')
		} else {
			w.writeHexEscape(c)
		}
		start = i + 1
	}
	if start < len(s) {
		w.Raw(s[start:])
	}
}

// URLFrag escapes a raw URL fragment (after '#') matching
// (&url.URL{Fragment: s}).EscapedFragment() followed by HTML attribute escaping.
func (w *Writer) URLFrag[S ~string | ~[]byte](s S) {
	if w.err != nil || len(s) == 0 {
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if urlFragSafe[c] {
			continue
		}
		if start < i {
			w.Raw(s[start:i])
		}
		if c == '&' {
			w.Raw("&amp;")
		} else {
			w.writeHexEscape(c)
		}
		start = i + 1
	}
	if start < len(s) {
		w.Raw(s[start:])
	}
}

func safeURL[S ~string | ~[]byte](s S) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '/', '?', '#':
			return true
		case ':':
			return allowedURLScheme(s[:i])
		}
	}
	return true
}

func safeSrcSetURL[S ~string | ~[]byte](s S) bool {
	if len(s) == 0 || s[0] == ',' || s[len(s)-1] == ',' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' {
			return false
		}
	}
	return safeURL(s)
}

func trimLeadingASCIIControlAndSpace[S ~string | ~[]byte](s S) S {
	for len(s) > 0 && s[0] <= ' ' {
		s = s[1:]
	}
	return s
}

func isHexByte(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func allowedURLScheme[S ~string | ~[]byte](s S) bool {
	return equalASCIIFold(s, "http") ||
		equalASCIIFold(s, "https") ||
		equalASCIIFold(s, "mailto") ||
		equalASCIIFold(s, "tel")
}

func equalASCIIFold[S ~string | ~[]byte](a S, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != b[i] {
			return false
		}
	}
	return true
}

var (
	urlAttrSafe  [256]bool
	urlPathSafe  [256]bool
	urlQuerySafe [256]bool
	urlFragSafe  [256]bool
)

func init() {
	for c := 0; c < 256; c++ {
		b := byte(c)
		alnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		unreserved := alnum || b == '-' || b == '_' || b == '.' || b == '~'

		// Matches html/template urlNormalizer safe bytes minus '&' (HTML-escaped
		// to &amp;) and '%' (handled inline to preserve valid %XX escapes).
		urlAttrSafe[c] = unreserved ||
			b == '!' || b == '#' || b == '$' || b == '*' || b == '+' ||
			b == ',' || b == '/' || b == ':' || b == ';' || b == '=' ||
			b == '?' || b == '@' || b == '[' || b == ']'

		urlQuerySafe[c] = unreserved

		// Matches net/url encodePathSegment minus '&' (which is HTML-escaped to &amp;).
		urlPathSafe[c] = unreserved ||
			b == '$' || b == '+' || b == ':' || b == '=' || b == '@'

		// Matches net/url encodeFragment minus '&' (which is HTML-escaped to &amp;).
		urlFragSafe[c] = unreserved ||
			b == '!' || b == '$' || b == '(' || b == ')' || b == '*' ||
			b == '+' || b == ',' || b == '/' || b == ':' || b == ';' || b == '=' || b == '?' || b == '@'
	}
}
