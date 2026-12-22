package tpl

import (
	"bytes"
	"html"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"testing"
)

func TestHTMLAndAttrEscaping(t *testing.T) {
	input := `a+b&c<d>e"f'g`
	want := `a+b&amp;c&lt;d&gt;e&#34;f&#39;g`

	var ws Writer
	ws.HTML(input)
	if got := ws.String(); got != want {
		t.Fatalf("HTML(%q) = %q, want %q", input, got, want)
	}
	if got := html.EscapeString(input); got != want {
		t.Fatalf("stdlib html.EscapeString mismatch: %q != %q", got, want)
	}

	var wb Writer
	wb.HTML([]byte(input))
	if got := wb.String(); got != want {
		t.Fatalf("HTML([]byte(%q)) = %q, want %q", input, got, want)
	}

	var wa Writer
	wa.Attr(input)
	if got := wa.String(); got != want {
		t.Fatalf("Attr(%q) = %q, want %q", input, got, want)
	}

	var wab Writer
	wab.Attr([]byte(input))
	if got := wab.String(); got != want {
		t.Fatalf("Attr([]byte(%q)) = %q, want %q", input, got, want)
	}

	// Exercise the >= 64-byte IndexByte fast path with clean strings, single/multiple
	// special characters at edges and middle, and named string/[]byte types.
	type namedStr string
	type namedBytes []byte
	longInputs := []string{
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		"&" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789'",
		"0123456789abcdef0123456789abcdef<tag attr=\"x\" & 'y'>0123456789abcdef0123456789abcdef0123456789abcdef",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef<a&b>\"'tail",
	}
	for _, in := range longInputs {
		wantLong := html.EscapeString(in)
		var w1, w2, w3, w4 Writer
		w1.HTML(in)
		w2.HTML([]byte(in))
		w3.HTML(namedStr(in))
		w4.HTML(namedBytes(in))
		for label, got := range map[string]string{
			"string":     w1.String(),
			"[]byte":     w2.String(),
			"namedStr":   w3.String(),
			"namedBytes": w4.String(),
		} {
			if got != wantLong {
				t.Fatalf("HTML[%s](len=%d) = %q, want %q", label, len(in), got, wantLong)
			}
		}
	}
}

func TestURLAttr(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"relative", "/item/1?a=1&b=2", "/item/1?a=1&amp;b=2"},
		{"relative_with_colon_after_slash", "/path/a:b", "/path/a:b"},
		{"protocol_relative", "//cdn.example.com/app.js", "//cdn.example.com/app.js"},
		{"query_with_colon", "?q=a:b&x=1", "?q=a:b&amp;x=1"},
		{"fragment", "#a:b", "#a:b"},
		{"http", "http://example.com/?a=1&b=2", "http://example.com/?a=1&amp;b=2"},
		{"https_upper", "HTTPS://example.test/?a=1", "HTTPS://example.test/?a=1"},
		{"https_preserves_pct", "https://example.com/p/r1600x900%2Cq45/a.jpg", "https://example.com/p/r1600x900%2Cq45/a.jpg"},
		{"preserves_lower_pct", "/a%2fb%2Fc%2Cd", "/a%2fb%2Fc%2Cd"},
		{"lone_and_bad_percent", "/a%2g/b%2/c%/d%%2f", "/a%252g/b%252/c%25/d%25%2f"},
		{"leading_space_trimmed", " https://example.org/p", "https://example.org/p"},
		{"leading_ctrl_trimmed", "\t\n/path ", "/path%20"},
		{"spaces_only", "   ", ""},
		{"trailing_space_encoded", "https://example.org/?erid= ", "https://example.org/?erid=%20"},
		{"nbsp_and_trailing_space", "https://example.org/?erid=test\u00a0id ", "https://example.org/?erid=test%c2%a0id%20"},
		{"utf8_and_spaces", "/статья/привет мир", "/%d1%81%d1%82%d0%b0%d1%82%d1%8c%d1%8f/%d0%bf%d1%80%d0%b8%d0%b2%d0%b5%d1%82%20%d0%bc%d0%b8%d1%80"},
		{"quote_and_parens", "/O'Neil_(artist)", "/O%27Neil_%28artist%29"},
		{"unsafe_ascii", `/a"b<c>d\e` + "`" + `f{g}h|i^j`, "/a%22b%3cc%3ed%5ce%60f%7bg%7dh%7ci%5ej"},
		{"plus_preserved", "/a+b?q=c+d", "/a+b?q=c+d"},
		{"mailto", "mailto:test@example.com?subject=a&b=c", "mailto:test@example.com?subject=a&amp;b=c"},
		{"tel", "tel:+71234567890", "tel:+71234567890"},
		{"javascript", "javascript:alert(1)", "#ZgotmplZ"},
		{"javascript_mixed", "  JaVaScRiPt:alert(1)", "#ZgotmplZ"},
		{"javascript_tab", "java\tscript:alert(1)", "#ZgotmplZ"},
		{"javascript_newline", "java\nscript:alert(1)", "#ZgotmplZ"},
		{"javascript_nul", "\x00javascript:alert(1)", "#ZgotmplZ"},
		{"vbscript", "vbscript:msgbox(1)", "#ZgotmplZ"},
		{"data_uri", "data:text/html,<script>alert(1)</script>", "#ZgotmplZ"},
		{"ftp_disallowed", "ftp://example.com/file", "#ZgotmplZ"},
		{"unknown_scheme", "custom:payload", "#ZgotmplZ"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ws, wb Writer
			ws.URLAttr(tt.in)
			wb.URLAttr([]byte(tt.in))
			if got := ws.String(); got != tt.want {
				t.Fatalf("URLAttr(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if got := wb.String(); got != tt.want {
				t.Fatalf("URLAttr([]byte(%q)) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}

	// Verify tiny streaming buffer flush path for lowercase %xx escapes.
	var out bytes.Buffer
	sw := &Writer{w: &out, b: make([]byte, 0, 2), flushAt: 2}
	sw.URLAttr("/a b\u00a0")
	if err := sw.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got, want := out.String(), "/a%20b%c2%a0"; got != want {
		t.Fatalf("stream URLAttr = %q, want %q", got, want)
	}
}

func TestURLAttrMatchesHTMLTemplateAllBytes(t *testing.T) {
	tmpl := htmltemplate.Must(htmltemplate.New("u").Parse(`<a href="{{.}}"></a>`))
	renderStd := func(u string) string {
		var b bytes.Buffer
		if err := tmpl.Execute(&b, u); err != nil {
			t.Fatalf("html/template.Execute(%q): %v", u, err)
		}
		s := b.String()
		s = strings.TrimPrefix(s, `<a href="`)
		s = strings.TrimSuffix(s, `"></a>`)
		// tpl intentionally keeps '+' verbatim instead of html/template's IE6 &#43;.
		return strings.ReplaceAll(s, "&#43;", "+")
	}

	inputs := make([]string, 0, 256+11)
	for c := 0; c < 256; c++ {
		inputs = append(inputs, "/"+string([]byte{byte(c)}))
	}
	inputs = append(inputs,
		"/%2f",
		"/%2F",
		"/%2C",
		"/%2g",
		"/%2",
		"/%",
		"/%%2f",
		"/O'Neil_(artist)",
		"/a?erid=test\u00a0id ",
		"/путь/с пробелом?a=1&b=2#якорь",
		"https://example.org/a/b?x=1&y=hello world",
	)

	for _, in := range inputs {
		want := renderStd(in)
		var ws, wb Writer
		ws.URLAttr(in)
		wb.URLAttr([]byte(in))
		if got := ws.String(); got != want {
			t.Fatalf("URLAttr(%q) = %q, want %q (html/template)", in, got, want)
		}
		if got := wb.String(); got != want {
			t.Fatalf("URLAttr([]byte(%q)) = %q, want %q (html/template)", in, got, want)
		}
	}
}

func TestURLAttrZeroAllocs(t *testing.T) {
	tw := Acquire()
	defer tw.Release()

	cases := []struct {
		name string
		in   string
	}{
		{"clean_ascii", "https://example.org/news/2026/12/article-slug"},
		{"with_amp", "https://example.org/search?q=go&page=2&sort=date"},
		{"with_utf8_and_space", "https://example.org/news/?erid=test\u00a0id "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tw.Reset()
			tw.URLAttr(tc.in)
			allocs := testing.AllocsPerRun(200, func() {
				tw.Reset()
				tw.URLAttr(tc.in)
			})
			if allocs != 0 {
				t.Fatalf("URLAttr(%q) = %.1f allocs/run, want 0", tc.in, allocs)
			}
		})
	}
}

func TestSrcSetURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty_rejected", "", "#ZgotmplZ"},
		{"internal_commas", "/images/tag/r1600x900,q45,p2/demo.jpg", "/images/tag/r1600x900,q45,p2/demo.jpg"},
		{"encoded_commas", "/p/r1600x900%2Cq45/demo.jpg", "/p/r1600x900%2Cq45/demo.jpg"},
		{"https_with_amp", "https://cdn.example.com/img.jpg?w=800&q=80", "https://cdn.example.com/img.jpg?w=800&amp;q=80"},
		{"space_injection", "/a.jpg 1x, https://evil.test/b.jpg", "#ZgotmplZ"},
		{"tab_injection", "/a.jpg\t2x", "#ZgotmplZ"},
		{"newline_injection", "/a.jpg\n2x", "#ZgotmplZ"},
		{"leading_comma", ",/a.jpg", "#ZgotmplZ"},
		{"trailing_comma", "/a.jpg,", "#ZgotmplZ"},
		{"javascript", "javascript:alert(1)", "#ZgotmplZ"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ws, wb Writer
			ws.SrcSetURL(tt.in)
			wb.SrcSetURL([]byte(tt.in))
			if got := ws.String(); got != tt.want {
				t.Fatalf("SrcSetURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if got := wb.String(); got != tt.want {
				t.Fatalf("SrcSetURL([]byte(%q)) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestURLPathMatchesStdlibAllBytes(t *testing.T) {
	for c := 0; c < 256; c++ {
		s := string([]byte{byte(c)})
		want := html.EscapeString(url.PathEscape(s))
		var ws, wb Writer
		ws.URLPath(s)
		wb.URLPath([]byte{byte(c)})
		if got := ws.String(); got != want {
			t.Fatalf("URLPath(0x%02x %q) = %q, want %q", c, s, got, want)
		}
		if got := wb.String(); got != want {
			t.Fatalf("URLPath([]byte{0x%02x} %q) = %q, want %q", c, s, got, want)
		}
	}

	var w Writer
	w.URLPath("a/b&c")
	if got, want := w.String(), "a%2Fb&amp;c"; got != want {
		t.Fatalf("URLPath(a/b&c) = %q, want %q", got, want)
	}
}

func TestURLQueryMatchesStdlibAllBytes(t *testing.T) {
	for c := 0; c < 256; c++ {
		s := string([]byte{byte(c)})
		want := url.QueryEscape(s)
		var ws, wb Writer
		ws.URLQuery(s)
		wb.URLQuery([]byte{byte(c)})
		if got := ws.String(); got != want {
			t.Fatalf("URLQuery(0x%02x %q) = %q, want %q", c, s, got, want)
		}
		if got := wb.String(); got != want {
			t.Fatalf("URLQuery([]byte{0x%02x} %q) = %q, want %q", c, s, got, want)
		}
	}

	var w Writer
	w.URLQuery("a b+c&d")
	if got, want := w.String(), "a+b%2Bc%26d"; got != want {
		t.Fatalf("URLQuery(a b+c&d) = %q, want %q", got, want)
	}
}

func TestURLFragMatchesStdlibAllBytes(t *testing.T) {
	for c := 0; c < 256; c++ {
		s := string([]byte{byte(c)})
		want := html.EscapeString((&url.URL{Fragment: s}).EscapedFragment())
		var ws, wb Writer
		ws.URLFrag(s)
		wb.URLFrag([]byte{byte(c)})
		if got := ws.String(); got != want {
			t.Fatalf("URLFrag(0x%02x %q) = %q, want %q", c, s, got, want)
		}
		if got := wb.String(); got != want {
			t.Fatalf("URLFrag([]byte{0x%02x} %q) = %q, want %q", c, s, got, want)
		}
	}

	var w Writer
	w.URLFrag("a b+c/d?x&y#%")
	if got, want := w.String(), "a%20b+c/d?x&amp;y%23%25"; got != want {
		t.Fatalf("URLFrag = %q, want %q", got, want)
	}
}

func BenchmarkHTML_Escaping(b *testing.B) {
	cases := []struct {
		name string
		in   string
	}{
		{"clean_1KiB", strings.Repeat("Plain headline text without special characters. ", 22)},
		{"tags_1KiB", strings.Repeat("<p>Article paragraph with <b>tags</b> and text.</p>\n", 20)},
		{"clean_64KiB", strings.Repeat("Plain headline text without special characters. ", 1366)},
		{"tags_64KiB", strings.Repeat("<p>Article paragraph with <b>tags</b> and text.</p>\n", 1260)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			tw := Acquire()
			defer tw.Release()
			b.ReportAllocs()
			for b.Loop() {
				tw.Reset()
				tw.HTML(tc.in)
			}
			b.ReportMetric(float64(len(tc.in)), "in-B/op")
		})
	}
}
