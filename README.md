# tpl

Write HTML and plain text with familiar Go template syntax. `tpl` compiles each page into a Go function that takes your data type. `go generate` checks field names, helper calls, and HTML escaping across every branch, including the ones your tests never reach.

Generated code reads fields directly, without reflection. Both the compiler and runtime use only the Go standard library.

In a [benchmark rendering 25 article previews](golden_bench_test.go), `tpl` was **about 40× faster** than Go's `html/template`, with zero allocations per render.

## Render a page

Requires Go 1.27 or newer.

```sh
go get -tool github.com/levmv/tpl/cmd/tplgen
```

Create `main.go`:

```go
package main

import (
	"fmt"

	"github.com/levmv/tpl"
)

//go:generate go tool tplgen

type SearchPage struct {
	Results []Result
}

type Result struct {
	Slug, Title, Summary string
}

func main() {
	page := SearchPage{Results: []Result{
		{Slug: "go/templates", Title: "Tips & tricks"},
	}}
	fmt.Print(tpl.RenderString(Search, &page))
}
```

Create `templates/search.html`:

```html
<ul>
  {{- range .Results}}
  <li>
    <a href="/posts/{{.Slug}}">{{.Title}}</a>
    {{- if .Summary}} — {{.Summary}}{{end}}
  </li>
  {{- else}}
  <li>No results.</li>
  {{- end}}
</ul>
```

```sh
go generate
go run .
```

The generator pairs `search.html` with `*SearchPage` by name and writes `Search` to `templates_gen.go`. Both the slash in the URL path segment and the ampersand in the title are escaped automatically:

```html
<ul>
  <li>
    <a href="/posts/go%2Ftemplates">Tips &amp; tricks</a>
  </li>
</ul>
```

If you write `{{.Description}}` inside the `if`, `go generate` catches it immediately even though the example has an empty summary:

```text
templates/search.html:5:27: type Result has no field or method Description
        {{- if .Summary}} — {{.Description}}{{end}}
                              ^^^^^^^^^^^^
```

## Add a page or reuse a fragment

Add `templates/profile.html` and a `ProfilePage` type in the same Go package, run `go generate`, and call `Profile`. There is no template registry to maintain.

To share a search result between pages, move the `<li>` into `templates/_result.html` and replace it with `{{template "result-row" .}}` inside the loop:

```html
{{define "result-row" -}}
<li>
  <a href="/posts/{{.Slug}}">{{.Title}}</a>
  {{- if .Summary}} — {{.Summary}}{{end}}
</li>
{{- end}}
```

The generator infers the parameter type of `result-row` from the call site (recursive partials are supported too). Every caller must pass compatible data; for a shared header, pass a common field such as `{{template "header" .Header}}`.

A file containing only `{{define}}` blocks can have any name, such as `menu.html`. Use a leading `_` to catch stray text outside those blocks.

Want to render a single row directly from an HTTP handler? Add `{{/* @data *Result */}}` right inside the `define` block to export `ResultRow`, then call `tpl.RenderString(ResultRow, &result)`.

To customize a generated page function, put these directives at the top of the template:
- `{{/* @data *View */}}` picks an explicit Go type (also supports value types, slices, `pkg.Type`, or `{{/* @data none */}}` for static templates with no data).
- `{{/* @func ShowProfile */}}` overrides the generated Go function or method name (inside a `define` block, `@func` requires `@data`).

### Share a page layout

Define a layout template in `templates/base.html` with a single `{{/* @content */}}` marker:

```html
{{define "base" -}}
<!doctype html>
<html>
<head><title>{{.Title}}</title></head>
<body>
  <main>{{/* @content */}}</main>
</body>
</html>
{{- end}}
```

Add a shared `PageBase` to the earlier `SearchPage` and set `page.Base.Title = "Search"` before rendering:

```go
type PageBase struct{ Title string }

type SearchPage struct {
	Base    PageBase
	Results []Result
}
```

Then attach the layout at the top of `templates/search.html` with `@layout`:

```html
{{/* @layout base .Base */ -}}
<ul>
  ...
</ul>
```

`Search` now renders the full document. The layout receives `.Base` (omit the argument for a layout with no data, or add `@data` on the layout to fix its type). In the page body, `$` refers to the page and `.` starts there too; only `.` changes inside `range` and `with`.

In HTML, place `@content` in text between tags and keep it outside `range`. Inside `if` or `with`, the page body runs only when that branch runs. To nest a sidebar layout inside `base`, put `{{/* @layout base . */}}` at the top of the sidebar layout.

## Render an HTTP response

Set headers and status first, then stream to an `http.ResponseWriter` or any other `io.Writer`. `WriteStream` uses a 16 KiB buffer and returns the first write error:

```go
err := tpl.WriteStream(w, Search, &page)
```

To finish rendering in memory before sending any bytes (e.g., to inspect `tw.Len()` or set `Content-Length` before writing headers), use a pooled buffer. Multiple renderers can write into the same buffer:

```go
tw := tpl.Acquire()
defer tw.Release()
Search(tw, &page)
_, err := tw.WriteTo(w)
```

Use `tw.Bytes()` before the next write, flush, reset, or release, or `tw.String()` for an independent copy.

## Adapting Go templates

`tpl` compiles a typed subset of `html/template` and `text/template`, including `if`, `with`, `range`, `else`, local variables (`:=` and `=`), pipelines, comparisons, `len`, `index`, methods with arguments, and named templates.

- Loop over slices or arrays. For a map, prepare a sorted slice in Go.
- Use `with` for optional struct pointers (dereferencing a nil pointer in a field chain like `.Parent.Year` panics as in Go); for a struct value, test a specific field.
- Print pointers to strings, numbers, and booleans directly. For example, `value="{{.Year}}"` gives `value=""` for a nil `*int` and `value="0"` for a pointer to zero. Conditions and helpers still receive the pointer: with a pointer to `false`, `{{with .Flag}}{{.}}{{end}}` prints `false`.
- Replace `{{printf "%.5f" .Percent}}` with a Go helper such as `{{formatPercent .Percent}}`.
- Use `and` and `or` in boolean conditions; use `if` / `else` or a Go helper for fallback values. (`not` works both in conditions and as a `bool` expression.)

### Helpers

To add a helper, define a function in the same Go package that returns one value. For example, `func shorten(s string) string` can be called as `{{shorten .Summary}}` or `{{.Summary | shorten}}`.

For helpers that need dependencies or configuration, pass `-recv "t *Templates"` to generate methods on `*Templates`. The generator looks up helpers on the receiver first (methods and function-typed fields), then in the package scope, and you render with `tpl.WriteStream(w, t.Search, &page)`.

<details>
<summary>Reuse a byte buffer in hot loops (tpl.Scratch)</summary>

For frequently formatted values (dates, URLs, short labels), accept `tpl.Scratch` as the first parameter and return `[]byte` (or `tpl.HTMLBytes` for trusted HTML):

```go
func shortDate(dst tpl.Scratch, t time.Time) []byte {
	return t.AppendFormat(dst, "2 Jan 2006")
}
```

Call it in templates without the buffer argument: `{{shortDate .Published}}`. The generator passes a reusable scratch buffer and applies the context-appropriate escaper. `tpl.Scratch` helpers may only be used as the final output expression of an action and must not retain `dst` after returning.

</details>

### HTML and URLs

Pass ordinary strings and byte slices as data; the generator chooses escaping from the surrounding HTML5 context.

| What you have | How to write it |
|---|---|
| A raw path segment, query value, or fragment | `href="/posts/{{.Slug}}"`, `href="/search?q={{.Query}}"`, or `href="/docs#{{.Section}}"`. Pass the unencoded value (no `urlquery` needed). |
| A complete URL | `href="{{.URL}}"`. Spaces and non-ASCII bytes are percent-encoded while valid `%XX` escapes are preserved. Build complete `mailto:` and `tel:` URLs in Go. Unsafe schemes render as `#ZgotmplZ`. |
| An optional attribute | `<option{{if .Selected}} selected{{end}}>` |
| A high-resolution image URL | `srcset="{{.RetinaURL}} 2x"`. Keep the descriptor static in the template. An empty or nil URL renders as `#ZgotmplZ`. |
| Trusted HTML | Use `tpl.HTML`, `tpl.HTMLBytes`, or `html/template.HTML` between tags (never inside attributes or `<textarea>`). These types bypass escaping. |
| Data for JavaScript | Prepare `tpl.JSON` with `tpl.MarshalJSON` or `tpl.RawJSON` in Go, then render `<script type="application/json">{{.Data}}</script>`. |

Quote dynamic attribute values. Keep executable `<script>` bodies, event handlers (`on*`), and `<style>` blocks static. Inline `style="..."` attributes accept numeric substitutions only.

### Plain text and email

Compile HTML and plain-text templates into a single Go file with one directive:

```go
//go:generate go tool tplgen -templates templates -templates "mail/*.html.tmpl" -text "mail/*.text.tmpl"
```

Put `{{/* @data *Order */ -}}` at the top of both `mail/order.html.tmpl` and `mail/order.text.tmpl` so the same Go model drives both renderers:

```go
htmlBody := tpl.RenderString(OrderHtml, &order)
textBody := tpl.RenderString(OrderText, &order)
```

`-text` writes strings and byte slices verbatim (for XML or RSS feeds, handle XML escaping in your helpers). Keep HTML and text files separate; layouts and fragments must use the same mode as the calling template.

## Regenerate and check

Run `go generate ./...` after editing templates, models, or helpers. `go build` compiles the generated file like any other Go source file.

Paths are relative to the package containing the directive. By default, `tplgen` reads `./templates` if it exists, otherwise the current directory; passing `-templates` or `-text` replaces that default.

- `-templates` — HTML file, glob, or directory (non-recursive; directories include `.html` and `.tmpl`). Repeat for multiple paths, e.g. `-templates templates -templates templates/partials`.
- `-text` — plain-text file, glob, or directory (non-recursive; directories include `.txt`, `.xml`, and `.tmpl`). Repeatable.
- `-out` — output Go file (default `templates_gen.go`).
- `-recv` — optional method receiver (e.g. `"t *Templates"`).
- `-pkg` — package name override (normally inferred from the target directory).
- `-check` — verify `-out` is up to date without modifying disk (also enabled by setting `TPLGEN_CHECK=1`).
- `-version` — print `tplgen` version and exit.

If you commit generated files, CI can verify they stay in sync using the exact flags from your `//go:generate` directives:

```sh
TPLGEN_CHECK=1 go generate -run '^//go:generate go tool tplgen([[:space:]]|$)' ./...
go test ./...
```

## License

[MIT License](LICENSE)
