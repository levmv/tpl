package htmlctx

import (
	"strings"
	"testing"
	"text/template/parse"
)

func analyze(t *testing.T, src string) Result {
	t.Helper()
	tree := parse.New("test.html")
	tree.Mode = parse.ParseComments | parse.SkipFuncCheck
	if _, err := tree.Parse(src, "", "", map[string]*parse.Tree{}); err != nil {
		t.Fatalf("parse(%q): %v", src, err)
	}
	return Analyze(tree.Root)
}

func actionKindsByExpr(res Result) map[string]ActionKind {
	out := make(map[string]ActionKind, len(res.Actions))
	for node, kind := range res.Actions {
		out[node.String()] = kind
	}
	return out
}

func TestOpeningTagConditionalAttributes(t *testing.T) {
	valid := []struct {
		name string
		tpl  string
		want map[string]ActionKind
	}{
		{
			name: "th_after_tag_name",
			tpl:  `<th{{if .A}} class="x"{{end}}>cell</th>`,
		},
		{
			name: "option_space_before_if_boolean_attr",
			tpl:  `<option value="month" {{if .Selected}}selected{{end}}>m</option>`,
		},
		{
			name: "option_no_space_before_if_leading_space_inside",
			tpl:  `<option value="{{.Value}}"{{if .Selected}} selected{{end}}>m</option>`,
			want: map[string]ActionKind{"{{.Value}}": ActionAttr},
		},
		{
			name: "img_with_retina_srcset",
			tpl:  `<img src="{{.URL}}"{{with .RetinaURL}} srcset="{{.}} 2x"{{end}}>`,
			want: map[string]ActionKind{
				"{{.URL}}": ActionURLWhole,
				"{{.}}":    ActionSrcSetURL,
			},
		},
		{
			name: "trim_markers_with_leading_space_inside",
			tpl:  `<option value="month"{{- if .Selected}} selected{{end}}>m</option>`,
		},
		{
			name: "if_else_boolean_attrs_followed_by_gt",
			tpl:  `<input {{if .A}}checked{{else}}disabled{{end}}>`,
		},
		{
			name: "if_else_boolean_attrs_followed_by_space_and_attr",
			tpl:  `<input {{if .A}}checked{{else}}disabled{{end}} name="x">`,
		},
		{
			name: "conditional_inside_regular_class_attr",
			tpl:  `<div class="card{{if .Active}} card--active{{end}}">{{.Title}}</div>`,
			want: map[string]ActionKind{"{{.Title}}": ActionHTML},
		},
		{
			name: "whole_json_script_wrapped_in_with",
			tpl:  `{{with .JSONLD}}<script type="application/ld+json">{{.}}</script>{{end}}`,
			want: map[string]ActionKind{"{{.}}": ActionScriptJSON},
		},
		{
			name: "range_whole_attrs_with_leading_space",
			tpl:  `<div{{range .Items}} data-id="{{.ID}}"{{end}}>ok</div>`,
			want: map[string]ActionKind{"{{.ID}}": ActionAttr},
		},
		{
			name: "script_src_allowed_as_url_attr",
			tpl:  `<script src="{{asset "public.js"}}" defer></script>`,
			want: map[string]ActionKind{`{{asset "public.js"}}`: ActionURLWhole},
		},
		{
			name: "meta_description_and_og_allowed",
			tpl:  `<meta name="description" content="{{.Desc}}"><meta property="og:title" content="{{.Title}}">`,
			want: map[string]ActionKind{
				"{{.Desc}}":  ActionAttr,
				"{{.Title}}": ActionAttr,
			},
		},
		{
			name: "static_valid_json_script_allowed",
			tpl:  `<script type="application/ld+json">{"@type":"Organization"}</script>`,
		},
	}

	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			res := analyze(t, tc.tpl)
			if len(res.Errors) != 0 {
				t.Fatalf("unexpected errors for %q: %v", tc.tpl, res.Errors)
			}
			got := actionKindsByExpr(res)
			if len(got) != len(tc.want) {
				t.Fatalf("actions = %v, want %v", got, tc.want)
			}
			for expr, wantKind := range tc.want {
				if got[expr] != wantKind {
					t.Fatalf("action %s = %s, want %s", expr, got[expr], wantKind)
				}
			}
		})
	}
}

func TestOpeningTagNegativeCases(t *testing.T) {
	invalid := []struct {
		name    string
		tpl     string
		wantSub string
	}{
		{
			name:    "split_attr_name_middle",
			tpl:     `<input dis{{if .A}}abl{{end}}ed>`,
			wantSub: "missing whitespace separator",
		},
		{
			name:    "split_attr_name_prefix",
			tpl:     `<input {{if .A}}dis{{end}}abled>`,
			wantSub: "missing whitespace separator",
		},
		{
			name:    "missing_space_after_tag_name",
			tpl:     `<div{{if .A}}id="x"{{end}}></div>`,
			wantSub: "missing whitespace separator",
		},
		{
			name:    "trim_marker_eats_space_before_attr",
			tpl:     `<option value="month" {{- if .Selected}}selected{{end}}>m</option>`,
			wantSub: "missing whitespace separator",
		},
		{
			name:    "missing_space_after_conditional_boolean_attr",
			tpl:     `<option value="month" {{if .Selected}}selected{{end}}disabled>m</option>`,
			wantSub: "missing whitespace separator",
		},
		{
			name:    "range_missing_separator_on_second_iteration",
			tpl:     `<div {{range .Items}}data-x="{{.}}"{{end}}>ok</div>`,
			wantSub: "subsequent range iteration",
		},
		{
			name:    "unclosed_quote_in_branch",
			tpl:     `<a {{if .A}}href="x{{end}}>link</a>`,
			wantSub: "incompatible HTML contexts",
		},
		{
			name:    "conditional_script_type_attr",
			tpl:     `<script{{if .A}} type="application/json"{{end}}></script>`,
			wantSub: "incompatible HTML contexts",
		},
		{
			name:    "conditional_inside_script_type_json_first",
			tpl:     `<script type="{{if .JSON}}application/json{{else}}text/plain{{end}}">{{.Data}}</script>`,
			wantSub: "not allowed inside <script type=...>",
		},
		{
			name:    "conditional_inside_script_type_plain_first",
			tpl:     `<script type="{{if .Plain}}text/plain{{else}}application/json{{end}}">{{.Data}}</script>`,
			wantSub: "not allowed inside <script type=...>",
		},
		{
			name:    "duplicate_script_type_attr",
			tpl:     `<script type="text/plain" type="application/json">{{.Data}}</script>`,
			wantSub: "duplicate type attribute",
		},
		{
			name:    "conditional_inside_meta_http_equiv",
			tpl:     `<meta http-equiv="{{if .R}}refresh{{else}}content-type{{end}}" content="{{.X}}">`,
			wantSub: "not allowed inside <meta http-equiv=...>",
		},
		{
			name:    "dynamic_tag_name",
			tpl:     `<{{.Tag}}>hi</p>`,
			wantSub: "dynamic HTML tag names",
		},
		{
			name:    "dynamic_closing_tag_name",
			tpl:     `<p>hi</{{.Tag}}>`,
			wantSub: "dynamic HTML tag names",
		},
		{
			name:    "dynamic_attr_name",
			tpl:     `<div {{.Attr}}="x"></div>`,
			wantSub: "dynamic attribute names",
		},
		{
			name:    "unquoted_dynamic_attr",
			tpl:     `<div class={{.Cls}}></div>`,
			wantSub: "unquoted attribute",
		},
		{
			name:    "meta_refresh_content_after_http_equiv",
			tpl:     `<meta http-equiv="refresh" content="{{.URL}}">`,
			wantSub: "meta[http-equiv=refresh][content]",
		},
		{
			name:    "meta_refresh_content_before_http_equiv",
			tpl:     `<meta content="{{.URL}}" http-equiv="refresh">`,
			wantSub: "meta[http-equiv=refresh][content]",
		},
		{
			name:    "meta_refresh_content_in_then_branch",
			tpl:     `<meta http-equiv="refresh" content="{{if .Now}}{{.Delay}}{{else}}10{{end}}">`,
			wantSub: "meta[http-equiv=refresh][content]",
		},
		{
			name:    "meta_refresh_content_in_else_branch",
			tpl:     `<meta http-equiv="refresh" content="{{if .Later}}10{{else}}{{.Delay}}{{end}}">`,
			wantSub: "meta[http-equiv=refresh][content]",
		},
		{
			name:    "meta_refresh_content_in_else_branch_reversed_attrs",
			tpl:     `<meta content="{{if .Later}}10{{else}}{{.Delay}}{{end}}" http-equiv="refresh">`,
			wantSub: "meta[http-equiv=refresh][content]",
		},
		{
			name:    "iframe_srcdoc",
			tpl:     `<iframe srcdoc="{{.HTML}}"></iframe>`,
			wantSub: "iframe[srcdoc]",
		},
		{
			name:    "object_data",
			tpl:     `<object data="{{.URL}}"></object>`,
			wantSub: "object[data]",
		},
		{
			name:    "event_handler_onclick",
			tpl:     `<button onclick="del({{.ID}})">Del</button>`,
			wantSub: "event handler",
		},
		{
			name:    "executable_script_body",
			tpl:     `<script>const x = {{.X}};</script>`,
			wantSub: "executable <script> body",
		},
		{
			name:    "style_element_body",
			tpl:     `<style>.a { width: {{.W}}px; }</style>`,
			wantSub: "inside <style>",
		},
		{
			name:    "html_comment_interpolation",
			tpl:     `<!-- {{.Secret}} -->`,
			wantSub: "HTML comments",
		},
		{
			name:    "template_call_inside_attr",
			tpl:     `<a title="{{template "x" .}}">ok</a>`,
			wantSub: "only allowed in HTML text",
		},
		{
			name:    "json_script_empty",
			tpl:     `<script type="application/json"></script>`,
			wantSub: "must contain a template action or valid static JSON",
		},
		{
			name:    "json_script_invalid_static",
			tpl:     `<script type="application/json">{bad</script>`,
			wantSub: "must contain a template action or valid static JSON",
		},
		{
			name:    "json_script_nbsp_whitespace",
			tpl:     "<script type=\"application/json\">\u00a0{{.AdCodes}}</script>",
			wantSub: "JSON whitespace",
		},
		{
			name:    "json_script_two_actions",
			tpl:     `<script type="application/json">{{.A}}{{.B}}</script>`,
			wantSub: "single template action",
		},
		{
			name:    "json_script_mixed_static",
			tpl:     `<script type="application/json">{"a":{{.A}}}</script>`,
			wantSub: "JSON whitespace",
		},
		{
			name:    "json_script_if_inside",
			tpl:     `<script type="application/json">{{if .A}}{{.A}}{{end}}</script>`,
			wantSub: "not allowed inside <script type=\"application/json\">",
		},
		{
			name:    "url_branch_path_vs_fragment_reports_subpositions",
			tpl:     `<a href="{{if .Ready}}/checkout{{else}}#{{end}}">Go</a>`,
			wantSub: "url path",
		},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			res := analyze(t, tc.tpl)
			if len(res.Errors) == 0 {
				t.Fatalf("expected error containing %q for %q, got none", tc.wantSub, tc.tpl)
			}
			joined := ""
			for _, e := range res.Errors {
				joined += e.Error() + "\n"
			}
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("errors = %q, want substring %q", joined, tc.wantSub)
			}
			if tc.name == "url_branch_path_vs_fragment_reports_subpositions" && !strings.Contains(joined, "url fragment") {
				t.Fatalf("expected url fragment in diagnostic: %q", joined)
			}
		})
	}
}

func TestURLAndSrcSetAndSpecialContexts(t *testing.T) {
	t.Run("exact_action_classification_by_position", func(t *testing.T) {
		res := analyze(t, `<a href="{{.URL}}">1</a>`+
			`<a href="/tag/{{.Slug}}">2</a>`+
			`<a href="/admin/news/{{.ID}}/edit">3</a>`+
			`<a href="/search?q={{.Q}}&amp;p={{.Page}}">4</a>`+
			`<a href="/items#{{.Idx}}">5</a>`+
			`<img src="https://metrics.example.test/watch/{{.Counter}}">`+
			`<script src="https://maps.example.test/2.1/?lang=en&amp;apikey={{.Key}}"></script>`+
			`<img srcset="{{.URL1}} 1x, {{.URL2}} 2x">`+
			`<div style="max-width: {{.W}}px"></div>`+
			`<textarea>{{.RawText}}</textarea>`+
			"<script type=\"application/json\"> \t\r\n{{.AdCodes}} \n</script>"+
			`<script type="application/ld+json">{{.JSONLD}}</script>`)

		if len(res.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", res.Errors)
		}

		want := map[string]ActionKind{
			"{{.URL}}":     ActionURLWhole,
			"{{.Slug}}":    ActionURLPath,
			"{{.ID}}":      ActionURLPath,
			"{{.Q}}":       ActionURLQuery,
			"{{.Page}}":    ActionURLQuery,
			"{{.Idx}}":     ActionURLFrag,
			"{{.Counter}}": ActionURLPath,
			"{{.Key}}":     ActionURLQuery,
			"{{.URL1}}":    ActionSrcSetURL,
			"{{.URL2}}":    ActionSrcSetURL,
			"{{.W}}":       ActionStyleAttr,
			"{{.RawText}}": ActionRCDATA,
			"{{.AdCodes}}": ActionScriptJSON,
			"{{.JSONLD}}":  ActionScriptJSON,
		}
		got := actionKindsByExpr(res)
		if len(got) != len(want) {
			t.Fatalf("actions = %v, want %v", got, want)
		}
		for expr, wantKind := range want {
			if got[expr] != wantKind {
				t.Fatalf("action %s = %s, want %s", expr, got[expr], wantKind)
			}
		}
	})

	t.Run("url_html_entities_before_and_after_first_action", func(t *testing.T) {
		for _, entity := range []string{"&amp;", "&#38;", "&#x26;"} {
			src := `<a href="/search?q=a` + entity + `page={{.Page}}">1</a>` +
				`<a href="/search?q={{.Q}}` + entity + `page={{.Page2}}">2</a>`
			res := analyze(t, src)
			if len(res.Errors) != 0 {
				t.Fatalf("entity %s unexpected errors: %v", entity, res.Errors)
			}
			got := actionKindsByExpr(res)
			for _, expr := range []string{"{{.Page}}", "{{.Q}}", "{{.Page2}}"} {
				if got[expr] != ActionURLQuery {
					t.Fatalf("entity %s: action %s = %s, want url_query", entity, expr, got[expr])
				}
			}
		}
	})

	t.Run("static_script_with_less_than_and_html_comment_with_tag", func(t *testing.T) {
		res := analyze(t, `<!--<option value="3years">old</option>-->`+
			`<script>for (var j=0; j<document.scripts.length; j++){}</script>`+
			`<p>{{.Title}}</p>`)
		if len(res.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", res.Errors)
		}
		got := actionKindsByExpr(res)
		if len(got) != 1 || got["{{.Title}}"] != ActionHTML {
			t.Fatalf("actions = %v, want {{.Title}}: html", got)
		}
	})

	t.Run("url_and_srcset_invalid", func(t *testing.T) {
		bad := []string{
			`<a href="{{.A}}{{.B}}">x</a>`,
			`<a href="{{.URL}}/extra">x</a>`,
			`<a href="tel:{{.Phone}}">x</a>`,
			`<a href="mailto:{{.Mail}}">x</a>`,
			`<a href="https://{{.Host}}/path">x</a>`,
			`<a href="/tag/{{.A}}{{.B}}">x</a>`,
			`<a href="/search?q={{.A}}{{.B}}">x</a>`,
			`<img srcset="{{.WholeList}}">`,
			`<img srcset="{{.URL}}2x">`,
			`<img srcset="{{.A}}{{.B}} 2x">`,
			`<a href="/a{{if .X}}?q={{end}}{{.V}}">x</a>`,
			`<svg><use xlink:href="javascript:{{.X}}" /></svg>`,
		}
		for _, tpl := range bad {
			res := analyze(t, tpl)
			if len(res.Errors) == 0 {
				t.Fatalf("expected error for %q, got none", tpl)
			}
		}
	})

	t.Run("svg_href_and_xlink_href_match", func(t *testing.T) {
		res := analyze(t, `<svg>`+
			`<use href="/icons/{{.PathA}}.svg" />`+
			`<use xlink:href="/icons/{{.PathB}}.svg" />`+
			`<use href="#{{.FragA}}" />`+
			`<use xlink:href="#{{.FragB}}" />`+
			`<use href="{{.WholeA}}" />`+
			`<use xlink:href="{{.WholeB}}" />`+
			`</svg>`)
		if len(res.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", res.Errors)
		}
		got := actionKindsByExpr(res)
		want := map[string]ActionKind{
			"{{.PathA}}":  ActionURLPath,
			"{{.PathB}}":  ActionURLPath,
			"{{.FragA}}":  ActionURLFrag,
			"{{.FragB}}":  ActionURLFrag,
			"{{.WholeA}}": ActionURLWhole,
			"{{.WholeB}}": ActionURLWhole,
		}
		for k, wk := range want {
			if got[k] != wk {
				t.Fatalf("action %s = %s, want %s", k, got[k], wk)
			}
		}
	})
}

func TestContentMarkerContext(t *testing.T) {
	valid := []struct {
		name string
		tpl  string
	}{
		{"top_level_text", `<!doctype html><html><body><main>{{/* @content */}}</main></body></html>`},
		{"trim_markers", `<main>{{- /* @content */ -}}</main>`},
		{"inside_if", `<body>{{if .Show}}<main>{{/* @content */}}</main>{{end}}</body>`},
		{"inside_if_else", `<body>{{if .Closed}}<p>closed</p>{{else}}<main>{{/* @content */}}</main>{{end}}</body>`},
		{"inside_with", `<body>{{with .Wrap}}<section>{{/* @content */}}</section>{{end}}</body>`},
		{"plain_comment_mentioning_content_in_attr", `<div title="{{/* note about @content */}}ok"></div>`},
	}
	for _, tc := range valid {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			res := analyze(t, tc.tpl)
			if len(res.Errors) != 0 {
				t.Fatalf("unexpected errors for %q: %v", tc.tpl, res.Errors)
			}
		})
	}

	invalid := []struct {
		name string
		tpl  string
	}{
		{"in_attr", `<div title="{{/* @content */}}"></div>`},
		{"in_url_attr", `<a href="{{/* @content */}}">x</a>`},
		{"in_textarea", `<textarea>{{/* @content */}}</textarea>`},
		{"in_script", `<script>{{/* @content */}}</script>`},
		{"in_script_json", `<script type="application/json">{{/* @content */}}</script>`},
		{"in_style", `<style>{{/* @content */}}</style>`},
		{"in_html_comment", `<!-- {{/* @content */}} -->`},
		{"in_open_tag", `<div {{/* @content */}}></div>`},
	}
	for _, tc := range invalid {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			res := analyze(t, tc.tpl)
			if len(res.Errors) == 0 {
				t.Fatalf("expected error for %q, got none", tc.tpl)
			}
			joined := ""
			for _, e := range res.Errors {
				joined += e.Error() + "\n"
			}
			if !strings.Contains(joined, "@content marker is only allowed in HTML text context") {
				t.Fatalf("errors = %q, want @content context error", joined)
			}
		})
	}
}
