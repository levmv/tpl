package compiler_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/levmv/tpl/internal/compiler"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}
	return root
}

func setupTempModule(t *testing.T, modName string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	goMod := "module " + modName + "\n\ngo 1.27\n\nrequire github.com/levmv/tpl v0.0.0\n\nreplace github.com/levmv/tpl => " + strconv.Quote(filepath.ToSlash(repoRoot(t))) + "\n"
	writeFile(t, filepath.Join(dir, "go.mod"), goMod)
	for rel, content := range files {
		writeFile(t, filepath.Join(dir, rel), content)
	}
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func runGoTest(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("go", "test", "-v", "./...")
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("go test in %s failed: %v\n%s", dir, err, out.String())
	}
}

// --- Example A: news site (separate views package, free functions, tpl.Scratch, textarea escaping) ---

func TestE2E_ExampleA_News(t *testing.T) {
	dir := setupTempModule(t, "example.test/news", map[string]string{
		"model/model.go": `package model

type CompressedText []byte
type CompressedShort []byte

type Summary struct {
	ID       int
	SourceID int
	Date     int64
	Title    string
	Short    CompressedShort
}

type Article struct {
	Summary
	Text CompressedText
}
`,
		"views/types.go": `package views

import (
	"strconv"

	"github.com/levmv/tpl"
	"example.test/news/model"
)

type Head struct {
	Title       string
	Description string
}

type ItemPage struct {
	Head     Head
	Item     *model.Article
	LastNews []model.Summary
}

type EditPage struct {
	Item model.Article
}

func articleHTML(b model.CompressedText) tpl.HTMLBytes  { return tpl.HTMLBytes(b) }
func shortHTML(b model.CompressedShort) tpl.HTMLBytes   { return tpl.HTMLBytes(b) }
func sourceName(item model.Summary) string {
	if item.SourceID == 1 {
		return "Daily Herald"
	}
	return "Regional Desk"
}
func formatDate(dst tpl.Scratch, ts int64) []byte {
	dst = append(dst, "ts:"...)
	return strconv.AppendInt(dst, ts, 10)
}
func itemURL(dst tpl.Scratch, item model.Summary) []byte {
	dst = append(dst, "/item/"...)
	return strconv.AppendInt(dst, int64(item.ID), 10)
}
`,
		"templates/_layout.html": `{{- define "head" -}}
<!DOCTYPE html><html><head><title>{{.Title}}</title>{{if .Description}}<meta name="description" content="{{.Description}}">{{end}}</head><body>
{{- end -}}
{{- define "foot" -}}
<footer>About</footer></body></html>
{{- end -}}`,
		"templates/item.html": `{{- template "head" .Head -}}
<div class="page">
  {{- if ne .Item.SourceID 42}}<div>{{formatDate .Item.Date}}</div>{{end}}
  <a href="/source/{{.Item.SourceID}}">{{sourceName .Item.Summary}}</a>
  <h1>{{.Item.Title}}</h1>
  <article>{{articleHTML .Item.Text}}</article>
  {{- range .LastNews}}
    <div class="row"><span>{{formatDate .Date}}</span><a href="{{itemURL .}}">{{.Title}}</a><div>{{shortHTML .Short}}</div></div>
  {{- end}}
</div>
{{- template "foot" -}}`,
		"templates/edit.html": `{{- template "head" .Item -}}
<textarea name="text">{{.Item.Text}}</textarea>
{{- template "foot" -}}`,
	})

	// Oops: edit.html passes .Item (*model.Article) to "head" while item.html passes .Head (Head).
	// Verify that catches the conflict first, then fix edit.html to pass Head!
	viewsDir := filepath.Join(dir, "views")
	_, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"../templates"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `template "head" expects`) {
		t.Fatalf("expected conflict error on head, got: %v", err)
	}

	// Fix edit.html so EditPage has Head and passes .Head.
	writeFile(t, filepath.Join(dir, "views/edit_type.go"), `package views

import "example.test/news/model"

type EditPageV2 struct {
	Head Head
	Item model.Article
}
`)
	writeFile(t, filepath.Join(dir, "templates/edit.html"), `{{/* @data *EditPageV2 */ -}}
{{- template "head" .Head -}}
<textarea name="text">{{.Item.Text}}</textarea>
{{- template "foot" -}}`)

	out, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"../templates"},
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}
	if !strings.Contains(string(out.Source), "tw.HTML(formatDate(tw.Scratch(),") {
		t.Fatalf("expected Scratch appender in generated source:\n%s", out.Source)
	}
	if !strings.Contains(string(out.Source), "tw.HTML(p.Item.Text)") {
		t.Fatalf("expected escaped textarea bytes in generated source:\n%s", out.Source)
	}

	// Add tests inside temp module comparing generated output against html/template.
	writeFile(t, filepath.Join(dir, "views/views_test.go"), `package views

import (
	"bytes"
	"html/template"
	"strconv"
	"strings"
	"testing"

	"github.com/levmv/tpl"
	"example.test/news/model"
)

func TestGeneratedParityAndEscaping(t *testing.T) {
	page := &ItemPage{
		Head: Head{Title: "News & <Updates>", Description: "Desc \"1\""},
		Item: &model.Article{
			Summary: model.Summary{ID: 10, SourceID: 1, Date: 12345, Title: "Title <1>"},
			Text:    model.CompressedText("<p>Body &amp; <b>bold</b></p>"),
		},
		LastNews: []model.Summary{
			{ID: 11, SourceID: 2, Date: 12340, Title: "Prev & More", Short: model.CompressedShort("<p>Lead</p>")},
		},
	}

	std := template.Must(template.New("item.html").Funcs(template.FuncMap{
		"articleHTML": func(b model.CompressedText) template.HTML { return template.HTML(b) },
		"shortHTML":   func(b model.CompressedShort) template.HTML { return template.HTML(b) },
		"sourceName":  sourceName,
		"formatDate":  func(ts int64) string { return "ts:" + strconv.FormatInt(ts, 10) },
		"itemURL":     func(it model.Summary) string { return "/item/" + strconv.Itoa(it.ID) },
	}).ParseFiles("../templates/_layout.html", "../templates/item.html"))

	var want bytes.Buffer
	if err := std.ExecuteTemplate(&want, "item.html", page); err != nil {
		t.Fatal(err)
	}

	mem := tpl.Acquire()
	Item(mem, page)
	gotMem := mem.String()
	mem.Release()

	var stream bytes.Buffer
	if err := tpl.WriteStream(&stream, Item, page); err != nil {
		t.Fatal(err)
	}

	if gotMem != want.String() {
		t.Fatalf("mem mismatch:\ngot:  %s\nwant: %s", gotMem, want.String())
	}
	if stream.String() != want.String() {
		t.Fatalf("stream mismatch:\ngot:  %s\nwant: %s", stream.String(), want.String())
	}

	// Verify textarea payload is HTML-escaped.
	edit := &EditPageV2{
		Head: Head{Title: "Edit"},
		Item: model.Article{Text: model.CompressedText("</textarea><script>alert(1)</script>")},
	}
	gotEdit := tpl.RenderString(Edit, edit)
	if strings.Contains(gotEdit, "</textarea><script>") {
		t.Fatalf("textarea payload unescaped: %s", gotEdit)
	}
	if !strings.Contains(gotEdit, "&lt;/textarea&gt;&lt;script&gt;") {
		t.Fatalf("missing escaped textarea payload: %s", gotEdit)
	}
}
`)

	runGoTest(t, dir)

	// Verify -check passes, then fails after modifying a template without touching disk.
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"../templates"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("-check should pass: %v", err)
	}

	beforeBytes, _ := os.ReadFile(filepath.Join(viewsDir, "templates_gen.go"))
	writeFile(t, filepath.Join(dir, "templates/_layout.html"), `{{- define "head" -}}
<!DOCTYPE html><html><head><title>{{.Title}}</title></head><body>
{{- end -}}
{{- define "foot" -}}
<footer>Changed</footer></body></html>
{{- end -}}`)

	_, checkErr := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"../templates"},
		Out:       "templates_gen.go",
		Check:     true,
	})
	if !errors.Is(checkErr, compiler.ErrOutOfDate) {
		t.Fatalf("expected ErrOutOfDate from -check, got: %v", checkErr)
	}
	afterBytes, _ := os.ReadFile(filepath.Join(viewsDir, "templates_gen.go"))
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("-check modified templates_gen.go on disk")
	}
}

// --- Example B: editorial portal (in-package site, -recv, multi-define, srcset, tpl.JSON, sidebar pair) ---

func TestE2E_ExampleB_Portal(t *testing.T) {
	dir := setupTempModule(t, "example.test/portal", map[string]string{
		"internal/site/templates.go": `package site

import (
	"html/template"

	"github.com/levmv/tpl"
)

type templates struct {
	asset func(string) string
}

func (t *templates) editorial(s string) tpl.HTML { return tpl.HTML(s) }

type pageView struct {
	Title   string
	AdCodes tpl.JSON
}

type singlePhotoView struct {
	URL       string
	RetinaURL string
	MaxWidth  int64
}

type flowItemView struct {
	URL   string
	Name  string
	Short string
}

type articleView struct {
	Page        pageView
	ID          int64
	Title       string
	Short       template.HTML
	Text        tpl.HTML
	SinglePhoto *singlePhotoView
	Related     []flowItemView
}

type staticPageView struct {
	Page pageView
	Body tpl.HTML
}
`,
		// Handler references not-yet-generated methods to verify IgnoreFuncBodies!
		"internal/site/handler.go": `package site

import "github.com/levmv/tpl"

func renderArticleForTest(t *templates, v *articleView) string {
	return tpl.RenderString(t.Article, v)
}
`,
		"internal/site/templates/layout.html": `{{define "head" -}}
<!DOCTYPE html><html><head><title>{{.Title}}</title><link rel="stylesheet" href="{{asset "public.css"}}"></head><body>
{{- end}}

{{define "foot" -}}
<script type="application/json" id="ads">{{.AdCodes}}</script><script src="{{asset "public.js"}}" defer></script></body></html>
{{- end}}

{{define "sidebar_head" -}}
{{template "head" .}}<div class="with-sidebar"><main>
{{- end}}

{{define "sidebar_foot" -}}
</main><aside>Sidebar</aside></div>{{template "foot" .}}
{{- end}}
`,
		"internal/site/templates/article.html": `{{define "article"}}{{/* @data *articleView */ -}}
{{template "head" .Page}}
<main data-id="{{.ID}}">
{{- template "article_body" . -}}
<div class="related">{{range .Related}}{{template "flow_item" .}}{{end}}</div>
</main>
{{template "foot" .Page}}
{{- end}}

{{define "article_body"}}{{/* @data *articleView */ -}}
<article>
<h1>{{.Title}}</h1>
{{- with .SinglePhoto}}
<div style="max-width: {{.MaxWidth}}px"><img src="{{.URL}}"{{with .RetinaURL}} srcset="{{.}} 2x"{{end}}></div>
{{- end}}
<div>{{.Short}}</div>
<div>{{.Text}}</div>
</article>
{{- end}}

{{define "flow_item"}}{{/* @data *flowItemView */ -}}
<div class="card"><a href="{{.URL}}">{{.Name}}</a><p>{{editorial .Short}}</p></div>
{{- end}}

{{define "static_page"}}{{/* @data *staticPageView */ -}}
{{template "sidebar_head" .Page}}{{.Body}}{{template "sidebar_foot" .Page}}
{{- end}}
`,
	})

	siteDir := filepath.Join(dir, "internal/site")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   siteDir,
		Templates: []string{"templates"},
		Recv:      "t *templates",
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}

	writeFile(t, filepath.Join(siteDir, "site_test.go"), `package site

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

func TestPortalGenerated(t *testing.T) {
	adJSON, err := tpl.MarshalJSON([]map[string]string{{"slot": "top", "html": "<b>ad</b>"}})
	if err != nil {
		t.Fatal(err)
	}
	tm := &templates{asset: func(name string) string { return "/assets/" + name }}

	v := &articleView{
		Page:  pageView{Title: "Feature", AdCodes: adJSON},
		ID:    42,
		Title: "Headline & More",
		Short: template.HTML("<p>Lead</p>"),
		Text:  tpl.HTML("<p>Body</p>"),
		SinglePhoto: &singlePhotoView{
			URL:       "/p/r800x500,q80/demo.jpg",
			RetinaURL: "/images/tag/r1600x900,q45,p2/demo.jpg",
			MaxWidth:  800,
		},
		Related: []flowItemView{
			{URL: "/a", Name: "Card 1", Short: "Lead &laquo;1&raquo;"},
			{URL: "/b", Name: "Card 2", Short: "Lead 2"},
		},
	}

	got := renderArticleForTest(tm, v)
	var stream bytes.Buffer
	if err := tpl.WriteStream(&stream, tm.Article, v); err != nil {
		t.Fatal(err)
	}
	if got != stream.String() {
		t.Fatalf("mem vs stream mismatch:\n%s\nvs\n%s", got, stream.String())
	}
	for _, want := range []string{
		"href=\"/assets/public.css\"",
		"style=\"max-width: 800px\"",
		"srcset=\"/images/tag/r1600x900,q45,p2/demo.jpg 2x\"",
		"Lead &laquo;1&raquo;",
		"\\u003cb\\u003ead\\u003c/b\\u003e",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}

	// Standalone article_body fragment + sidebar_head/sidebar_foot page.
	body := tpl.RenderString(tm.ArticleBody, v)
	if !strings.HasPrefix(body, "<article>") {
		t.Fatalf("unexpected article_body: %s", body)
	}
	sp := tpl.RenderString(tm.StaticPage, &staticPageView{
		Page: pageView{Title: "About"},
		Body: tpl.HTML("<p>Info</p>"),
	})
	if !strings.Contains(sp, "<div class=\"with-sidebar\"><main><p>Info</p></main><aside>Sidebar</aside></div>") {
		t.Fatalf("unexpected static_page: %s", sp)
	}
}
`)

	runGoTest(t, dir)
}

// --- Example C: directory (methods with args, range...else, single-eval, $, non-addressable T->*T, named primitives) ---

func TestE2E_ExampleC_DirectoryAndSemantics(t *testing.T) {
	dir := setupTempModule(t, "example.test/directory", map[string]string{
		"app/types.go": `package app

import "github.com/levmv/tpl"

type Score int32
type BadgeLabel string
type FeatureFlag bool

type pageBase struct {
	Title string
}

type city struct {
	Slug string
}

type phone struct {
	Number string
}

func (p phone) TelURL() string { return "tel:" + p.Number }

type tag struct {
	Name string
	Slug string
}

func (t tag) URL(c city) string { return "/" + c.Slug + "/tag/" + t.Slug }

type badge struct {
	Text BadgeLabel
}

type companyView struct {
	Base               pageBase
	Name               string
	City               city
	Phones             []phone
	SinglePhoneDisplay string
	Tags               []tag
	Rating             Score
	Featured           FeatureFlag
	AdminMask          int
	LoadTagsCalls      *int
}

func (v *companyView) CanAccess(bit int) bool { return v.AdminMask&bit != 0 }

func (v *companyView) GetTags() []tag {
	if v.LoadTagsCalls != nil {
		*v.LoadTagsCalls++
	}
	return v.Tags
}

func makeBadge(s BadgeLabel) badge { return badge{Text: s} }

type templates struct{}

func (t *templates) keepTpl() tpl.HTML { return "" }
`,
		"app/templates/company.html": `{{define "head" -}}
<title>{{.Title}}</title>
{{- end}}

{{define "badge_view" -}}
<span class="badge">{{.Text}}</span>
{{- end}}

{{define "tag_list" -}}
{{- range $i, $t := .}}{{if $i}}, {{end}}<a href="{{$t.URL $.City}}">{{$t.Name}}</a>{{end -}}
{{- end}}

{{define "company"}}{{/* @data *companyView */ -}}
{{template "head" .Base}}
<h1>{{.Name}}</h1>
<span data-score="{{.Rating}}" data-featured="{{.Featured}}">{{template "badge_view" (makeBadge "Top")}}</span>
{{- if .CanAccess 32}}<a href="/admin">Admin</a>{{end}}
{{- if eq (len .Phones) 1}}
<a href="{{(index .Phones 0).TelURL}}">{{.SinglePhoneDisplay}}</a>
{{- else if gt (len .Phones) 1}}
<ul>{{range .Phones}}<li><a href="{{.TelURL}}">{{.Number}}</a></li>{{end}}</ul>
{{- end}}
{{- range $i, $t := .GetTags}}{{if $i}} | {{end}}<a href="{{$t.URL $.City}}">{{$t.Name}}</a>{{else}}<span>No tags for {{.Name}}</span>{{end}}
{{- end}}
`,
	})

	appDir := filepath.Join(dir, "app")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   appDir,
		Templates: []string{"templates"},
		Recv:      "t *templates",
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}

	writeFile(t, filepath.Join(appDir, "app_test.go"), `package app

import (
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

func TestDirectorySemantics(t *testing.T) {
	tm := &templates{}

	// Case 1: 1 phone, 2 tags, admin access bit set -> GetTags called ONCE!
	calls := 0
	v1 := &companyView{
		Base:               pageBase{Title: "Acme"},
		Name:               "Acme Corp",
		City:               city{Slug: "metro"},
		Phones:             []phone{{Number: "+15550100"}},
		SinglePhoneDisplay: "+1 555-0100",
		Tags:               []tag{{Name: "Food", Slug: "food"}, {Name: "Cafe", Slug: "cafe"}},
		Rating:             95,
		Featured:           true,
		AdminMask:          32,
		LoadTagsCalls:      &calls,
	}
	got1 := tpl.RenderString(tm.Company, v1)
	if calls != 1 {
		t.Fatalf("GetTags called %d times, want 1", calls)
	}
	for _, want := range []string{
		"<title>Acme</title>",
		"data-score=\"95\" data-featured=\"true\"",
		"<span class=\"badge\">Top</span>",
		"<a href=\"/admin\">Admin</a>",
		"<a href=\"tel:+15550100\">+1 555-0100</a>",
		"<a href=\"/metro/tag/food\">Food</a> | <a href=\"/metro/tag/cafe\">Cafe</a>",
	} {
		if !strings.Contains(got1, want) {
			t.Fatalf("v1 missing %q in:\n%s", want, got1)
		}
	}

	// Case 2: 2 phones, 0 tags -> range else keeps outer dot (.Name), GetTags called ONCE!
	calls2 := 0
	v2 := &companyView{
		Base:          pageBase{Title: "Beta"},
		Name:          "Beta LLC",
		City:          city{Slug: "metro"},
		Phones:        []phone{{Number: "+111"}, {Number: "+222"}},
		LoadTagsCalls: &calls2,
	}
	got2 := tpl.RenderString(tm.Company, v2)
	if calls2 != 1 {
		t.Fatalf("GetTags called %d times on empty slice, want 1", calls2)
	}
	if !strings.Contains(got2, "<span>No tags for Beta LLC</span>") {
		t.Fatalf("expected range else with outer dot: %s", got2)
	}
	if !strings.Contains(got2, "<ul><li><a href=\"tel:+111\">+111</a></li><li><a href=\"tel:+222\">+222</a></li></ul>") {
		t.Fatalf("expected 2-phone list: %s", got2)
	}
}
`)

	runGoTest(t, dir)
}

// --- Example D: store (recursive menu, repeatable -templates, .tmpl, *tpl.JSON, all 4 dev workflows) ---

func TestE2E_ExampleD_StoreAndDeveloperWorkflows(t *testing.T) {
	dir := setupTempModule(t, "example.test/store", map[string]string{
		"internal/views/models.go": `package views

import "github.com/levmv/tpl"

type NavItem struct {
	Name     string
	URL      string
	Open     bool
	Children []NavItem
}

type PageData struct {
	Title string
	Nav   []NavItem
}

type ProductMiniView struct {
	Title  string
	URL    string
	Price  int
	Strike int
}

type SearchPageData struct {
	PageData PageData
	HasQuery bool
	Products []ProductMiniView
	JSONLD   *tpl.JSON
}

type CategoryPageData struct {
	PageData PageData
	Heading  string
	Products []ProductMiniView
}

type Templates struct{}
`,
		"web/layouts/public.tmpl": `{{define "menu" -}}
<ul>{{range .}}<li><a href="{{.URL}}">{{.Name}}</a>{{if and .Open .Children}}{{template "menu" .Children}}{{end}}</li>{{end}}</ul>
{{- end}}

{{define "head" -}}
<!DOCTYPE html><html><head><title>{{.Title}}</title></head><body><nav>{{template "menu" .Nav}}</nav>
{{- end}}

{{define "foot" -}}
</body></html>
{{- end}}
`,
		"web/public/partials/product_card.tmpl": `{{define "product-card" -}}
<article class="card"><a href="{{.URL}}">{{.Title}}</a><span>{{.Price}}</span>{{if .Strike}}<del>{{.Strike}}</del>{{end}}</article>
{{- end}}
`,
		"web/public/search.tmpl": `{{/* @data *SearchPageData */ -}}
{{template "head" .PageData}}
<section class="search">
{{- if .HasQuery}}
  {{- range .Products}}{{template "product-card" .}}{{else}}<p>Nothing found.</p>{{end}}
{{- end}}
</section>
{{- with .JSONLD}}<script type="application/ld+json">{{.}}</script>{{end}}
{{template "foot" .PageData}}`,
		"web/public/category.tmpl": `{{/* @data *CategoryPageData */ -}}
{{template "head" .PageData}}
<h1>{{.Heading}}</h1>
{{- range .Products}}{{template "product-card" .}}{{end}}
{{template "foot" .PageData}}`,
	})

	viewsDir := filepath.Join(dir, "internal/views")
	tplArgs := []string{
		"../../web/public",
		"../../web/public/partials",
		"../../web/layouts/public.tmpl",
	}

	// Compile initial store templates (recursive menu + 2 pages sharing product-card + *tpl.JSON).
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: tplArgs,
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("initial compile: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "store_test.go"), `package views

import (
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

func TestStoreRecursiveMenuAndOptionalJSONLD(t *testing.T) {
	tm := &Templates{}
	nav := []NavItem{
		{
			Name: "Catalog", URL: "/catalog", Open: true,
			Children: []NavItem{{Name: "Tools", URL: "/catalog/tools"}},
		},
		{
			Name: "Closed", URL: "/closed", Open: false,
			Children: []NavItem{{Name: "Hidden", URL: "/closed/hidden"}},
		},
	}

	ld, err := tpl.RawJSON([]byte(`+"`"+`{"@type":"SearchResultsPage","name":"A</script>&B"}`+"`"+`))
	if err != nil {
		t.Fatal(err)
	}
	got := tpl.RenderString(tm.Search, &SearchPageData{
		PageData: PageData{Title: "Search", Nav: nav},
		HasQuery: true,
		Products: []ProductMiniView{{Title: "Drill", URL: "/p/1", Price: 100, Strike: 120}},
		JSONLD:   &ld,
	})
	for _, want := range []string{
		"<li><a href=\"/catalog\">Catalog</a><ul><li><a href=\"/catalog/tools\">Tools</a></li></ul></li>",
		"<li><a href=\"/closed\">Closed</a></li>",
		"<del>120</del>",
		"<script type=\"application/ld+json\">{\"@type\":\"SearchResultsPage\",\"name\":\"A\\u003c/script\\u003e\\u0026B\"}</script>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Hidden") {
		t.Fatalf("closed child menu should not render: %s", got)
	}

	// Nil *tpl.JSON omits the script block completely.
	gotNoLD := tpl.RenderString(tm.Search, &SearchPageData{
		PageData: PageData{Title: "Empty"},
		HasQuery: true,
	})
	if strings.Contains(gotNoLD, "application/ld+json") {
		t.Fatalf("nil JSONLD should omit script tag: %s", gotNoLD)
	}
	if !strings.Contains(gotNoLD, "<p>Nothing found.</p>") {
		t.Fatalf("expected range else message: %s", gotNoLD)
	}
}
`)
	runGoTest(t, dir)

	// Workflow 1: Add a new page without touching any central template registry.
	writeFile(t, filepath.Join(dir, "web/public/about.tmpl"), `{{/* @data *PageData */ -}}
{{template "head" .}}<h1>About</h1>{{template "foot" .}}`)
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: tplArgs,
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compile after adding about.tmpl: %v", err)
	}
	genSrc, _ := os.ReadFile(filepath.Join(viewsDir, "templates_gen.go"))
	if !strings.Contains(string(genSrc), "func (t *Templates) About(") {
		t.Fatalf("expected generated About method:\n%s", genSrc)
	}

	// Workflow 2: Typo in rare branch of shared partial + independent error in category.tmpl.
	// Must produce ONE deduplicated error for product-card mentioning "(and 1 more)"
	// AND the independent error in category.tmpl in the same single run!
	writeFile(t, filepath.Join(dir, "web/public/partials/product_card.tmpl"), `{{define "product-card" -}}
<article class="card"><a href="{{.URL}}">{{.Title}}</a><span>{{.Price}}</span>{{if .Strike}}<del>{{.OldPrice}}</del>{{end}}</article>
{{- end}}
`)
	writeFile(t, filepath.Join(dir, "web/public/category.tmpl"), `{{/* @data *CategoryPageData */ -}}
{{template "head" .PageData}}
<h1>{{.MissingHeading}}</h1>
{{- range .Products}}{{template "product-card" .}}{{end}}
{{template "foot" .PageData}}`)

	_, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: tplArgs,
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
	})
	var diags compiler.Diagnostics
	if !errors.As(err, &diags) {
		t.Fatalf("expected Diagnostics, got: %T %v", err, err)
	}
	if len(diags) != 2 {
		t.Fatalf("expected 2 independent deduplicated errors, got %d:\n%s", len(diags), diags.Error())
	}
	errText := diags.Error()
	for _, want := range []string{
		"web/public/partials/product_card.tmpl:2:",
		"ProductMiniView",
		"OldPrice",
		"(and 1 more)",
		"web/public/category.tmpl:3:",
		"MissingHeading",
	} {
		if !strings.Contains(errText, want) {
			t.Fatalf("diagnostics missing %q:\n%s", want, errText)
		}
	}

	// Workflow 3: Fix product-card with updated markup -> both search and category pick it up.
	writeFile(t, filepath.Join(dir, "web/public/partials/product_card.tmpl"), `{{define "product-card" -}}
<article class="card card--v2"><a href="{{.URL}}">{{.Title}}</a><span>{{.Price}}</span>{{if .Strike}}<del>{{.Strike}}</del>{{end}}</article>
{{- end}}
`)
	writeFile(t, filepath.Join(dir, "web/public/category.tmpl"), `{{/* @data *CategoryPageData */ -}}
{{template "head" .PageData}}
<h1>{{.Heading}}</h1>
{{- range .Products}}{{template "product-card" .}}{{end}}
{{template "foot" .PageData}}`)
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: tplArgs,
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("recompile after partial edit: %v", err)
	}
	writeFile(t, filepath.Join(viewsDir, "partial_update_test.go"), `package views

import (
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

func TestSharedPartialUpdatedBothPages(t *testing.T) {
	tm := &Templates{}
	p := []ProductMiniView{{Title: "Saw", URL: "/p/2", Price: 50}}
	s := tpl.RenderString(tm.Search, &SearchPageData{HasQuery: true, Products: p})
	c := tpl.RenderString(tm.Category, &CategoryPageData{Heading: "Tools", Products: p})
	if !strings.Contains(s, "card--v2") || !strings.Contains(c, "card--v2") {
		t.Fatalf("updated partial missing:\nsearch: %s\ncategory: %s", s, c)
	}
}
`)
	runGoTest(t, dir)

	// Workflow 4: Passing CategoryPageData to Search must fail Go compilation at call site.
	writeFile(t, filepath.Join(viewsDir, "mismatch_compile.go"), `package views

import "github.com/levmv/tpl"

func wrongModel(tm *Templates, c *CategoryPageData) string {
	return tpl.RenderString(tm.Search, c)
}
`)
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = dir
	var buildOut bytes.Buffer
	cmd.Stdout = &buildOut
	cmd.Stderr = &buildOut
	if err := cmd.Run(); err == nil {
		t.Fatal("expected go build to fail on mismatched model type")
	} else if !strings.Contains(buildOut.String(), "mismatch_compile.go") {
		t.Fatalf("expected build error at mismatch_compile.go, got:\n%s", buildOut.String())
	}
}

// --- Intentional escaping rules (URLPath, URLQuery, FloatQuery, URLFrag, tel:, HTML '+', srcset %2C) ---

func TestE2E_IntentionalEscapingRules(t *testing.T) {
	dir := setupTempModule(t, "example.test/escaping", map[string]string{
		"views/types.go": `package views

type PageData struct {
	Slug   string
	Q      string
	Num    float64
	Frag   string
	TelURL string
	Text   string
	Retina string
}
`,
		"views/page.html": `{{/* @data *PageData */ -}}
<a href="/tag/{{.Slug}}">1</a>` +
			`<a href="/search?q={{.Q}}&amp;n={{.Num}}">2</a>` +
			`<a href="/p#{{.Frag}}">3</a>` +
			`<a href="{{.TelURL}}">4</a>` +
			`<p>{{.Text}}</p>` +
			`<img srcset="{{.Retina}} 2x">`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "escaping_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestIntentionalEscapingOutput(t *testing.T) {
	got := tpl.RenderString(Page, &PageData{
		Slug:   "a/b&c",
		Q:      "a b+c&d",
		Num:    1e20,
		Frag:   "a b+c/d?x&y#%",
		TelURL: "tel:+71234567890",
		Text:   "a+b",
		Retina: "/p/r1600x900%2Cq45/a.jpg",
	})
	want := `+"`"+`<a href="/tag/a%2Fb&amp;c">1</a>`+
		`<a href="/search?q=a+b%2Bc%26d&amp;n=1e%2B20">2</a>`+
		`<a href="/p#a%20b+c/d?x&amp;y%23%25">3</a>`+
		`<a href="tel:+71234567890">4</a>`+
		`<p>a+b</p>`+
		`<img srcset="/p/r1600x900%2Cq45/a.jpg 2x">`+"`"+`
	if got != want {
		t.Fatalf("output mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}
`)
	runGoTest(t, dir)
}

// --- Re-generation overlay test (old templates_gen.go has wrong package name) & ambiguous @data pkg.Type ---

func TestRegenerationOverlayWithWrongOldPackageName(t *testing.T) {
	dir := setupTempModule(t, "example.test/regen", map[string]string{
		"views/types.go": `package views

type HomePage struct {
	Title string
}
`,
		// Existing generated file has an outdated package name that would normally break `go list`.
		"views/templates_gen.go": `// Code generated by tplgen; DO NOT EDIT.
package oldbrokenname

func Stale() { this_does_not_compile() }
`,
		"views/home.html": `<h1>{{.Title}}</h1>`,
	})

	viewsDir := filepath.Join(dir, "views")
	out, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"home.html"},
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("re-generation with broken old output file failed: %v", err)
	}
	if !strings.Contains(string(out.Source), "package views") {
		t.Fatalf("expected package views:\n%s", out.Source)
	}
	runGoTest(t, dir)
}

func TestAmbiguousPackageImportInDataDirective(t *testing.T) {
	dir := setupTempModule(t, "example.test/ambig", map[string]string{
		"a/pkg/types.go": `package pkg
type Item struct { Name string }
`,
		"b/pkg/types.go": `package pkg
type Item struct { Title string }
`,
		"views/f1.go": `package views
import "example.test/ambig/a/pkg"
var _ pkg.Item
`,
		"views/f2.go": `package views
import "example.test/ambig/b/pkg"
var _ pkg.Item
`,
		"views/item.html": `{{/* @data *pkg.Item */}}<h1>{{.Name}}</h1>`,
	})

	_, err := compiler.Compile(compiler.Config{
		WorkDir:   filepath.Join(dir, "views"),
		Templates: []string{"item.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), "ambiguous package name") {
		t.Fatalf("expected ambiguous package name error, got: %v", err)
	}
}

// --- Negative diagnostics tests covering compiler restrictions ---

func TestCompilerNegativeDiagnostics(t *testing.T) {
	dir := setupTempModule(t, "example.test/neg", map[string]string{
		"views/types.go": `package views

import (
	"strconv"

	"github.com/levmv/tpl"
)

type Sub struct {
	URL string
}

type Page struct {
	Title    string
	Trusted  tpl.HTML
	TrustedB tpl.HTMLBytes
	Data     tpl.JSON
	MapField map[string]int
	SubVal   Sub
	Ptr      *Sub
	Count    int
}

func fmtDate(dst tpl.Scratch, n int) []byte {
	return strconv.AppendInt(dst, int64(n), 10)
}

func wrap(s []byte) string { return string(s) }
`,
	})
	viewsDir := filepath.Join(dir, "views")

	cases := []struct {
		name    string
		tpl     string
		wantSub string
	}{
		{
			name:    "raw_builtin_forbidden",
			tpl:     `{{/* @data *Page */}}<div>{{raw .Title}}</div>`,
			wantSub: `builtin "raw" is not supported`,
		},
		{
			name:    "trusted_html_in_textarea",
			tpl:     `{{/* @data *Page */}}<textarea>{{.Trusted}}</textarea>`,
			wantSub: "only allowed in HTML text context",
		},
		{
			name:    "trusted_html_bytes_in_attr",
			tpl:     `{{/* @data *Page */}}<div title="{{.TrustedB}}"></div>`,
			wantSub: "only allowed in HTML text context",
		},
		{
			name:    "string_in_style_attr",
			tpl:     `{{/* @data *Page */}}<div style="color: {{.Title}}"></div>`,
			wantSub: "only numeric Go types are allowed inside style",
		},
		{
			name:    "json_outside_script",
			tpl:     `{{/* @data *Page */}}<p>{{.Data}}</p>`,
			wantSub: `only be rendered inside <script type="application/json">`,
		},
		{
			name:    "string_inside_json_script",
			tpl:     `{{/* @data *Page */}}<script type="application/json">{{.Title}}</script>`,
			wantSub: "requires tpl.JSON or *tpl.JSON",
		},
		{
			name:    "scratch_in_var_decl",
			tpl:     `{{/* @data *Page */}}{{$d := fmtDate .Count}}<span>{{$d}}</span>`,
			wantSub: "final output expression",
		},
		{
			name:    "scratch_in_arg",
			tpl:     `{{/* @data *Page */}}<span>{{wrap (fmtDate .Count)}}</span>`,
			wantSub: "final output expression",
		},
		{
			name:    "scratch_in_non_final_pipeline",
			tpl:     `{{/* @data *Page */}}<span>{{.Count | fmtDate | wrap}}</span>`,
			wantSub: "final output expression",
		},
		{
			name:    "value_returning_or_outside_if",
			tpl:     `{{/* @data *Page */}}<p>{{or .Title "fallback"}}</p>`,
			wantSub: `builtin "or" is only supported as a boolean condition`,
		},
		{
			name:    "range_over_map",
			tpl:     `{{/* @data *Page */}}{{range .MapField}}<span>{{.}}</span>{{end}}`,
			wantSub: "range over map",
		},
		{
			name:    "if_on_struct_value",
			tpl:     `{{/* @data *Page */}}{{if .SubVal}}<span>ok</span>{{end}}`,
			wantSub: "struct value of type Sub cannot be used as a condition",
		},
		{
			name:    "with_on_struct_value",
			tpl:     `{{/* @data *Page */}}{{with .SubVal}}<span>{{.URL}}</span>{{end}}`,
			wantSub: "struct value of type Sub cannot be used as a condition",
		},
		{
			name:    "pointer_passed_to_explicit_value_data",
			tpl:     `{{define "sub"}}{{/* @data Sub */}}<span>{{.URL}}</span>{{end}}{{define "main"}}{{/* @data *Page */}}{{template "sub" .Ptr}}{{end}}`,
			wantSub: "expects value Sub, got pointer *Sub",
		},
		{
			name:    "recursive_partial_type_mismatch",
			tpl:     `{{define "rec"}}{{template "rec" .Title}}{{end}}{{define "main"}}{{/* @data *Page */}}{{template "rec" .}}{{end}}`,
			wantSub: `template "rec" expects *Page, got string`,
		},
		{
			name:    "generated_func_collides_with_type_in_package",
			tpl:     `{{define "page"}}{{/* @data *Page */}}<h1>{{.Title}}</h1>{{end}}`,
			wantSub: `generated function "Page" conflicts with existing declaration`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(viewsDir, "case.html")
			writeFile(t, path, tc.tpl)
			_, err := compiler.Compile(compiler.Config{
				WorkDir:   viewsDir,
				Templates: []string{path},
				Out:       "templates_gen.go",
			})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestDuplicateDefineReportsBothFiles(t *testing.T) {
	dir := setupTempModule(t, "example.test/dup", map[string]string{
		"views/types.go": `package views
type Page struct { Title string }
`,
		"views/a.html": `{{define "head"}}<title>{{.Title}}</title>{{end}}{{define "main"}}{{/* @data *Page */}}{{template "head" .}}{{end}}`,
		"views/b.html": `{{define "head"}}<h1>{{.Title}}</h1>{{end}}`,
	})
	_, err := compiler.Compile(compiler.Config{
		WorkDir:   filepath.Join(dir, "views"),
		Templates: []string{"a.html", "b.html"},
		Out:       "templates_gen.go",
	})
	if err == nil {
		t.Fatal("expected duplicate template error")
	}
	msg := err.Error()
	if !strings.Contains(msg, `duplicate template definition "head"`) || !strings.Contains(msg, "a.html") || !strings.Contains(msg, "b.html") {
		t.Fatalf("unexpected error: %s", msg)
	}
}

func TestEdgeCases_AliasesKeywordsShadowingNilAndUTF8Caret(t *testing.T) {
	dir := setupTempModule(t, "example.test/edges", map[string]string{
		"views/types.go": `package views

import (
	"strconv"

	"github.com/levmv/tpl"
)

type AliasHTML = tpl.HTML
type AliasScratch = tpl.Scratch
type AliasJSON = tpl.JSON

type Item struct {
	Name string
	TS   int64
}

func (i *Item) PtrLabel() string { return "[" + i.Name + "]" }

func makeItem(name string) Item { return Item{Name: name} }

func date(dst AliasScratch, ts int64) []byte {
	return strconv.AppendInt(dst, ts, 10)
}

type EdgePage struct {
	Body     AliasHTML
	Payload  AliasJSON
	Items    []Item
	Fallback Item
	Ptr      *Item
}
`,
		// Exercises: type aliases, Go keyword & helper-shadowing vars ($type, $date, $len),
		// shadowed range var ($x), reassigning struct range var without mutating slice,
		// nil comparison, and addressable local var calling a pointer-receiver method.
		"views/edge.html": `<div>{{.Body}}</div>` +
			`<script type="application/json">{{.Payload}}</script>` +
			`{{if eq .Ptr nil}}<span>nil</span>{{end}}` +
			`{{$b := makeItem "ok"}}<span>{{$b.PtrLabel}}</span>` +
			`{{range $type, $date := .Items}}` +
			`<span>{{date $date.TS}}#{{$type}}</span>` +
			`{{$date = $.Fallback}}<span>{{.Name}}/{{$date.Name}}</span>` +
			`{{end}}` +
			`{{range $len := .Items}}{{$len := "shadowed"}}<em>{{$len}}</em>{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"edge.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "edge_test.go"), `package views

import (
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

func TestEdgeCasesRun(t *testing.T) {
	j, err := tpl.MarshalJSON(map[string]int{"ok": 1})
	if err != nil {
		t.Fatal(err)
	}
	items := []Item{{Name: "Orig", TS: 77}}
	got := tpl.RenderString(Edge, &EdgePage{
		Body:     AliasHTML("<b>raw</b>"),
		Payload:  j,
		Items:    items,
		Fallback: Item{Name: "Fall"},
		Ptr:      nil,
	})
	for _, want := range []string{
		"<div><b>raw</b></div>",
		"<script type=\"application/json\">{\"ok\":1}</script>",
		"<span>nil</span>",
		"<span>[ok]</span>",
		"<span>77#0</span>",
		"<span>Orig/Fall</span>",
		"<em>shadowed</em>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if items[0].Name != "Orig" {
		t.Fatalf("reassigning range variable mutated caller slice: %+v", items[0])
	}
}
`)
	runGoTest(t, dir)

	// Verify UTF-8 Cyrillic column & caret alignment, pointer method on non-addressable value,
	// internal partial Go name collision, and invalid @func identifier.
	writeFile(t, filepath.Join(viewsDir, "bad_utf8.html"), "{{/* @data *EdgePage */}}<p>Привет {{.Missing}}</p>")
	_, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"bad_utf8.html"},
		Out:       "templates_gen.go",
	})
	var diags compiler.Diagnostics
	if !errors.As(err, &diags) || len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic, got: %v", err)
	}
	// Column of `.Missing` in `{{/* @data *EdgePage */}}<p>Привет {{.Missing}}</p>` is rune column 38.
	wantRuneCol := len([]rune("{{/* @data *EdgePage */}}<p>Привет {{")) + 1
	if diags[0].Col != wantRuneCol {
		t.Fatalf("UTF-8 rune Col = %d, want %d\n%s", diags[0].Col, wantRuneCol, diags[0].Error())
	}

	writeFile(t, filepath.Join(viewsDir, "bad_ptrmethod.html"), `{{/* @data *EdgePage */}}<span>{{(makeItem "x").PtrLabel}}</span>`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"bad_ptrmethod.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), "non-addressable") {
		t.Fatalf("expected non-addressable pointer method error, got: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "bad_partial_clash.html"),
		`{{define "item_card"}}<span>{{.Name}}</span>{{end}}`+
			`{{define "item-card"}}<b>{{.Name}}</b>{{end}}`+
			`{{define "p"}}{{/* @data *EdgePage */}}{{template "item_card" .Fallback}}{{template "item-card" .Fallback}}{{end}}`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"bad_partial_clash.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `generated function name "renderItemCard" conflicts`) {
		t.Fatalf("expected partial Go name collision error, got: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "bad_func_dir.html"), `{{/* @data *EdgePage */}}{{/* @func 123bad */}}<p>x</p>`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"bad_func_dir.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), "valid Go identifier") {
		t.Fatalf("expected invalid @func identifier error, got: %v", err)
	}
}

func TestScopingAndAssignmentMatchesHTMLTemplate(t *testing.T) {
	dir := setupTempModule(t, "example.test/scoping", map[string]string{
		"views/types.go": `package views

type Row struct{ Name string }

type View struct {
	Title    string
	Other    string
	Rows     []Row
	Tags     []string
	Fallback Row
	Wrap     func(string) string
}
`,
		"views/cases.html": "" +
			`{{define "range_struct"}}{{/* @data *View */}}{{range $r := .Rows}}{{$r = $.Fallback}}{{.Name}}/{{$r.Name}}{{end}}{{end}}` +
			`{{define "range_scalar"}}{{/* @data *View */}}{{range $t := .Tags}}{{$t = "Z"}}{{.}}/{{$t}}{{end}}{{end}}` +
			`{{define "range_assign"}}{{/* @data *View */}}{{$r := .Fallback}}{{range $r = .Rows}}{{.Name}}/{{$r.Name}};{{end}}last={{$r.Name}}{{end}}` +
			`{{define "if_assign"}}{{/* @data *View */}}{{$x := .Title}}{{if $x = .Other}}y{{end}}{{$x}}{{end}}` +
			`{{define "elseif_assign"}}{{/* @data *View */}}{{$x := .Title}}{{if false}}a{{else if $x = .Other}}b{{end}}{{$x}}{{end}}` +
			`{{define "with_else_shadow"}}{{/* @data *View */}}{{$x := .Other}}{{with $x := .Title}}{{$x}}{{else}}<b>{{$x}}</b>{{end}}{{end}}` +
			`{{define "with_else_only"}}{{/* @data *View */}}{{with $x := .Title}}{{$x}}{{else}}<b>{{$x}}</b>{{end}}{{end}}` +
			`{{define "with_else_dot"}}{{/* @data *View */}}{{with $x := .Title}}{{.}}{{else}}<b>{{.Other}}</b>{{end}}{{end}}` +
			`{{define "with_reassign_dot"}}{{/* @data *View */}}{{with $x := .Other}}{{$x = "Z"}}{{.}}/{{$x}}{{end}}{{end}}` +
			`{{define "with_assign"}}{{/* @data *View */}}{{$x := .Other}}{{with $x = .Title}}ok:{{.}}/{{$x}}{{else}}no:{{.Other}}/{{$x}}{{end}}|{{$x}}{{end}}` +
			`{{define "call_func_var"}}{{/* @data *View */}}{{$fn := .Wrap}}{{$fn .Other}}{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"cases.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"cases.html"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "scoping_test.go"), `package views

import (
	"bytes"
	"html/template"
	"testing"

	"github.com/levmv/tpl"
)

func TestScopingMatchesStdlib(t *testing.T) {
	raw := "" +
		`+"`"+`{{define "range_struct"}}{{range $r := .Rows}}{{$r = $.Fallback}}{{.Name}}/{{$r.Name}}{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "range_scalar"}}{{range $t := .Tags}}{{$t = "Z"}}{{.}}/{{$t}}{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "range_assign"}}{{$r := .Fallback}}{{range $r = .Rows}}{{.Name}}/{{$r.Name}};{{end}}last={{$r.Name}}{{end}}`+"`"+` +
		`+"`"+`{{define "if_assign"}}{{$x := .Title}}{{if $x = .Other}}y{{end}}{{$x}}{{end}}`+"`"+` +
		`+"`"+`{{define "elseif_assign"}}{{$x := .Title}}{{if false}}a{{else if $x = .Other}}b{{end}}{{$x}}{{end}}`+"`"+` +
		`+"`"+`{{define "with_else_shadow"}}{{$x := .Other}}{{with $x := .Title}}{{$x}}{{else}}<b>{{$x}}</b>{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "with_else_only"}}{{with $x := .Title}}{{$x}}{{else}}<b>{{$x}}</b>{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "with_else_dot"}}{{with $x := .Title}}{{.}}{{else}}<b>{{.Other}}</b>{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "with_reassign_dot"}}{{with $x := .Other}}{{$x = "Z"}}{{.}}/{{$x}}{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "with_assign"}}{{$x := .Other}}{{with $x = .Title}}ok:{{.}}/{{$x}}{{else}}no:{{.Other}}/{{$x}}{{end}}|{{$x}}{{end}}`+"`"+`

	tmpl := template.Must(template.New("cases").Parse(raw))

	dataNonEmpty := &View{
		Title:    "A",
		Other:    "B",
		Rows:     []Row{{Name: "Orig"}},
		Tags:     []string{"alpha"},
		Fallback: Row{Name: "Fall"},
		Wrap:     func(s string) string { return "[" + s + "]" },
	}
	dataEmptyTitle := &View{
		Title:    "",
		Other:    "B",
		Rows:     []Row{{Name: "Orig"}},
		Tags:     []string{"alpha"},
		Fallback: Row{Name: "Fall"},
		Wrap:     func(s string) string { return "[" + s + "]" },
	}

	checks := []struct {
		name string
		fn   func(*tpl.Writer, *View)
		data *View
		want string
	}{
		{"range_struct", RangeStruct, dataNonEmpty, "Orig/Fall"},
		{"range_scalar", RangeScalar, dataNonEmpty, "alpha/Z"},
		{"range_assign", RangeAssign, dataNonEmpty, "Orig/Orig;last=Orig"},
		{"if_assign", IfAssign, dataNonEmpty, "yB"},
		{"elseif_assign", ElseifAssign, dataNonEmpty, "bB"},
		{"with_else_shadow", WithElseShadow, dataEmptyTitle, "<b></b>"},
		{"with_else_only", WithElseOnly, dataEmptyTitle, "<b></b>"},
		{"with_else_dot", WithElseDot, dataEmptyTitle, "<b>B</b>"},
		{"with_reassign_dot", WithReassignDot, dataEmptyTitle, "B/Z"},
		{"with_assign", WithAssign, dataEmptyTitle, "no:B/|"},
		{"with_assign", WithAssign, dataNonEmpty, "ok:A/A|A"},
	}

	for _, tc := range checks {
		var std bytes.Buffer
		if err := tmpl.ExecuteTemplate(&std, tc.name, tc.data); err != nil {
			t.Fatalf("%s stdlib execute: %v", tc.name, err)
		}
		got := tpl.RenderString(tc.fn, tc.data)
		if got != std.String() || got != tc.want {
			t.Fatalf("%s: tpl=%q, stdlib=%q, want=%q", tc.name, got, std.String(), tc.want)
		}
	}
	if dataNonEmpty.Rows[0].Name != "Orig" {
		t.Fatalf("Rows mutated: %+v", dataNonEmpty.Rows)
	}
	if got := tpl.RenderString(CallFuncVar, dataNonEmpty); got != "[B]" {
		t.Fatalf("CallFuncVar = %q, want %q", got, "[B]")
	}
}
`)
	runGoTest(t, dir)
}

func TestCodegenBuildSafetyAndConstants(t *testing.T) {
	dir := setupTempModule(t, "example.test/codegen", map[string]string{
		"views/types.go": `package views

type Char byte
type Text []byte
type Row struct{ Name string }

type View struct {
	Title  string
	Other  string
	Flag   bool
	Byte   uint8
	U64    uint64
	Rows   []Row
	Arr    [2]string
	Text   Text
	Chars  []Char
}

func amount(n int64) int64 { return n * 10 }
func p() string            { return "helper-p" }
func tw() string           { return "helper-tw" }
`,
		"views/ok.html": `{{define "ok"}}{{/* @data *View */}}` +
			`{{range $_, $v := .Rows}}<span>{{$v.Name}}</span>{{end}}` +
			`{{range $_, $v := .Rows}}<em>{{$_}}:{{$v.Name}}</em>{{end}}` +
			`{{if eq .Flag (eq .Title .Other)}}<b>nested1</b>{{end}}` +
			`{{if eq (eq .Title .Other) .Flag}}<b>nested2</b>{{end}}` +
			`<p>{{amount 2}}|{{amount 1.0}}</p>` +
			`{{$x := 1.0}}{{$r := 'a'}}{{$h := 0x1e}}<i>{{$x}}|{{$r}}|{{$h}}</i>` +
			`{{if eq .Byte 255}}<u>byte-ok</u>{{end}}` +
			`{{if eq .U64 9223372036854775808}}<u>u64-ok</u>{{end}}` +
			`<q>{{.Text}}</q>` +
			`<s>{{p}} {{tw}}</s>` +
			`<small>{{index .Arr 1}}</small>` +
			`{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	outPath := filepath.Join(viewsDir, "templates_gen.go")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"ok.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run ok: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"ok.html"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check ok: %v", err)
	}
	goodBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(viewsDir, "ok_test.go"), `package views

import (
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

func TestCodegenOK(t *testing.T) {
	got := tpl.RenderString(Ok, &View{
		Title: "A",
		Other: "A",
		Flag:  true,
		Byte:  255,
		U64:   9223372036854775808,
		Rows:  []Row{{Name: "R1"}},
		Arr:   [2]string{"zero", "one"},
		Text:  Text("hi&ok"),
	})
	for _, want := range []string{
		"<span>R1</span>",
		"<em>0:R1</em>",
		"<b>nested1</b>",
		"<b>nested2</b>",
		"<p>20|10</p>",
		"<i>1|97|30</i>",
		"<u>byte-ok</u>",
		"<u>u64-ok</u>",
		"<q>hi&amp;ok</q>",
		"<s>helper-p helper-tw</s>",
		"<small>one</small>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
}
`)
	runGoTest(t, dir)

	// Every invalid case must fail compilation AND leave the previously generated
	// valid templates_gen.go completely untouched on disk.
	badCases := []struct {
		name    string
		tpl     string
		wantSub string
	}{
		{
			name:    "call_string_var_with_arg",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$x := .Title}}{{$x .Other}}{{end}}`,
			wantSub: "cannot call non-function $x",
		},
		{
			name:    "pipe_into_string_var",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$x := "s"}}{{.Title | $x}}{{end}}`,
			wantSub: "cannot call non-function $x",
		},
		{
			name:    "typed_local_int_to_int64",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$n := 2}}{{amount $n}}{{end}}`,
			wantSub: "has type int, want int64",
		},
		{
			name:    "with_local_int_to_int64",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{with 2}}{{amount .}}{{end}}{{end}}`,
			wantSub: "has type int, want int64",
		},
		{
			name:    "if_local_int_to_int64",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{if $n := 2}}{{amount $n}}{{end}}{{end}}`,
			wantSub: "has type int, want int64",
		},
		{
			name:    "decl_untyped_nil",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$x := nil}}{{end}}`,
			wantSub: "cannot use untyped nil in variable declaration",
		},
		{
			name:    "uint8_overflow_high",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{if eq .Byte 256}}x{{end}}{{end}}`,
			wantSub: "cannot be represented as uint8",
		},
		{
			name:    "uint8_overflow_negative",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{if eq .Byte -1}}x{{end}}{{end}}`,
			wantSub: "cannot be represented as uint8",
		},
		{
			name:    "float_truncated_for_int64",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{amount 1.5}}{{end}}`,
			wantSub: "cannot be represented as int64",
		},
		{
			name:    "huge_int_literal_output",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{9223372036854775808}}{{end}}`,
			wantSub: "overflows int",
		},
		{
			name:    "huge_int_local_decl",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$n := 9223372036854775808}}{{$n}}{{end}}`,
			wantSub: "overflows int",
		},
		{
			name:    "negative_slice_index",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{(index .Rows -1).Name}}{{end}}`,
			wantSub: "must be non-negative",
		},
		{
			name:    "array_index_out_of_bounds",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{index .Arr 2}}{{end}}`,
			wantSub: "out of bounds",
		},
		{
			name:    "named_byte_elem_slice",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{.Chars}}{{end}}`,
			wantSub: "cannot render value of type []Char directly",
		},
		{
			name:    "if_assign_undeclared",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{if $missing = .Other}}x{{end}}{{end}}`,
			wantSub: "cannot assign to undeclared variable $missing",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			badFile := filepath.Join(viewsDir, "bad.html")
			writeFile(t, badFile, tc.tpl)
			_, err := compiler.Run(compiler.Config{
				WorkDir:   viewsDir,
				Templates: []string{badFile},
				Out:       "templates_gen.go",
			})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			afterBytes, readErr := os.ReadFile(outPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(afterBytes) != string(goodBytes) {
				t.Fatalf("failed Run modified existing templates_gen.go on disk")
			}
		})
	}
}

func TestSameNameDefineAsFile(t *testing.T) {
	dir := setupTempModule(t, "example.test/samename", map[string]string{
		"views/types.go": `package views
type View struct { Title string }
`,
		"views/same.html":  `{{define "same.html"}}{{/* @data *View */}}<h1>{{.Title}}</h1>{{end}}`,
		"views/other.html": `{{/* @data *View */}}<p>{{.Title}}</p>`,
	})

	viewsDir := filepath.Join(dir, "views")

	// Case 1: same.html as the sole template file.
	out, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"same.html"},
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("single same.html failed: %v", err)
	}
	if !strings.Contains(string(out.Source), "func Same(") {
		t.Fatalf("expected func Same in generated code:\n%s", out.Source)
	}

	// Case 2: same.html alongside other.html.
	out, err = compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"same.html", "other.html"},
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("same.html + other.html failed: %v", err)
	}
	if !strings.Contains(string(out.Source), "func Same(") || !strings.Contains(string(out.Source), "func Other(") {
		t.Fatalf("expected both Same and Other in generated code:\n%s", out.Source)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"same.html", "other.html"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("-check failed: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "same_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestSameAndOther(t *testing.T) {
	if got := tpl.RenderString(Same, &View{Title: "Hi"}); got != "<h1>Hi</h1>" {
		t.Fatalf("Same = %q", got)
	}
	if got := tpl.RenderString(Other, &View{Title: "Hi"}); got != "<p>Hi</p>" {
		t.Fatalf("Other = %q", got)
	}
}
`)
	runGoTest(t, dir)

	// Case 3: top-level content AND {{define "same.html"}} in same file -> duplicate error.
	writeFile(t, filepath.Join(viewsDir, "both.html"), `<div>top</div>{{define "both.html"}}{{/* @data *View */}}<h1>{{.Title}}</h1>{{end}}`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"both.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `duplicate page template "both.html"`) {
		t.Fatalf("expected duplicate error for both.html, got: %v", err)
	}
}

func TestDiagnostics_ParseErrorLineAndCallChain(t *testing.T) {
	dir := setupTempModule(t, "example.test/diags", map[string]string{
		"views/types.go": `package views
type Card struct { Title string }
type Nav struct { Name string; Children []Nav }
type Page struct { Cards []Card; Nav []Nav }
`,
		"views/broken_syntax.html": "{{/* @data *Page */}}\n<div>\n<p>line 3</p>\n<p>line 4</p>\n<p>line 5</p>\n<p>{{.Cards[0]}}</p>\n</div>\n",
		"views/page.html":          "{{/* @data *Page */}}\n<main>\n{{template \"list\" .Cards}}\n</main>\n",
		"views/list.html":          "{{define \"list\"}}\n<ul>\n{{range .}}\n{{template \"card\" .}}\n{{end}}\n</ul>\n{{end}}\n",
		"views/card.html":          "{{define \"card\"}}\n<li>{{.Missing}}</li>\n{{end}}\n",
		"views/rec_page.html":      "{{/* @data *Page */}}\n{{template \"nav\" .Nav}}\n",
		"views/rec_nav.html":       "{{define \"nav\"}}{{range .}}{{template \"nav\" .Children}}{{.Missing}}{{end}}{{end}}\n",
	})

	viewsDir := filepath.Join(dir, "views")

	// Parse error on line 6 must report line 6 and underline line 6 (not line 1).
	_, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"broken_syntax.html"},
		Out:       "templates_gen.go",
	})
	var diags compiler.Diagnostics
	if !errors.As(err, &diags) || len(diags) != 1 {
		t.Fatalf("expected 1 parse diagnostic, got: %v", err)
	}
	if diags[0].Line != 6 {
		t.Fatalf("parse error Line = %d, want 6\n%s", diags[0].Line, diags[0].Error())
	}
	if !strings.Contains(diags[0].SourceLine, "{{.Cards[0]}}") {
		t.Fatalf("parse error SourceLine = %q, want line 6", diags[0].SourceLine)
	}

	// Call chain page -> list -> card must display path up to entrypoint.
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html", "list.html", "card.html"},
		Out:       "templates_gen.go",
	})
	if err == nil {
		t.Fatal("expected error for missing field in card")
	}
	msg := err.Error()
	for _, want := range []string{
		`template "card" called from`,
		"list.html:4",
		"<- ",
		"page.html:3",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q in diagnostic:\n%s", want, msg)
		}
	}

	// Recursive partial must terminate cleanly and report entrypoint caller.
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"rec_page.html", "rec_nav.html"},
		Out:       "templates_gen.go",
	})
	if err == nil {
		t.Fatal("expected error for missing field in recursive nav")
	}
	if !strings.Contains(err.Error(), "rec_page.html:2") {
		t.Fatalf("expected rec_page.html:2 in recursive call chain:\n%s", err.Error())
	}
}

func TestTextMode_MixedHTMLAndTextAndModelRename(t *testing.T) {
	dir := setupTempModule(t, "example.test/mailpkg", map[string]string{
		"mail/types.go": `package mail

import (
	"strconv"

	"github.com/levmv/tpl"
)

type OrderLine struct {
	Name  string
	Price int64
}

type OrderMail struct {
	Number string
	Buyer  string
	Paid   bool
	Note   []byte
	Lines  []OrderLine
}

func formatPrice(dst tpl.Scratch, cents int64) []byte {
	dst = strconv.AppendInt(dst, cents/100, 10)
	dst = append(dst, '.')
	rem := cents % 100
	if rem < 10 {
		dst = append(dst, '0')
	}
	return strconv.AppendInt(dst, rem, 10)
}
`,
		"mail/tpl/_partials.html.tmpl": `{{define "html_footer"}}<p>Order #{{.Number}} for {{.Buyer}}</p>{{end}}`,
		"mail/tpl/order.html.tmpl": `{{define "order_html"}}{{/* @data *OrderMail */}}` +
			`<h1>Order #{{.Number}}</h1><p>Buyer: {{.Buyer}}</p>` +
			`<ul>{{range .Lines}}<li>{{.Name}}: ${{formatPrice .Price}}</li>{{end}}</ul>` +
			`{{template "html_footer" .}}{{end}}`,
		"mail/tpl/_partials.text.tmpl": `{{define "text_footer"}}-- Order #{{.Number}} for {{.Buyer}}{{end}}`,
		"mail/tpl/order.text.tmpl": `{{define "order_text"}}{{/* @data *OrderMail */}}` +
			`Order #{{.Number}} (paid={{.Paid}})` + "\n" +
			`Buyer: {{.Buyer}}` + "\n" +
			`Note: {{.Note}}` + "\n" +
			`{{range .Lines}}- {{.Name}}: ${{formatPrice .Price}}` + "\n" + `{{end}}` +
			`{{template "text_footer" .}}{{end}}`,
	})

	mailDir := filepath.Join(dir, "mail")
	cfg := compiler.Config{
		WorkDir:   mailDir,
		Templates: []string{"tpl/*.html.tmpl"},
		Text:      []string{"tpl/*.text.tmpl"},
		Out:       "templates_gen.go",
	}
	if _, err := compiler.Run(cfg); err != nil {
		t.Fatalf("compiler.Run mixed: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   mailDir,
		Templates: cfg.Templates,
		Text:      cfg.Text,
		Out:       cfg.Out,
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check mixed: %v", err)
	}

	writeFile(t, filepath.Join(mailDir, "mail_test.go"), `package mail

import (
	"bytes"
	"testing"
	"text/template"

	"github.com/levmv/tpl"
)

func TestMixedHTMLAndText(t *testing.T) {
	data := &OrderMail{
		Number: "A-100",
		Buyer:  `+"`Alice & <Bob>`"+`,
		Paid:   true,
		Note:   []byte(`+"`Leave at \"front\" door & ring`"+`),
		Lines: []OrderLine{
			{Name: `+"`Tea & Cup`"+`, Price: 1205},
			{Name: `+"`<Mug>`"+`, Price: 500},
		},
	}

	gotHTML := tpl.RenderString(OrderHtml, data)
	wantHTML := "<h1>Order #A-100</h1><p>Buyer: Alice &amp; &lt;Bob&gt;</p>" +
		"<ul><li>Tea &amp; Cup: $12.05</li><li>&lt;Mug&gt;: $5.00</li></ul>" +
		"<p>Order #A-100 for Alice &amp; &lt;Bob&gt;</p>"
	if gotHTML != wantHTML {
		t.Fatalf("HTML mismatch:\ngot:  %q\nwant: %q", gotHTML, wantHTML)
	}

	rawText := `+"`"+`{{define "text_footer"}}-- Order #{{.Number}} for {{.Buyer}}{{end}}`+"`"+` +
		`+"`"+`{{define "order_text"}}Order #{{.Number}} (paid={{.Paid}})
Buyer: {{.Buyer}}
Note: {{printf "%s" .Note}}
{{range .Lines}}- {{.Name}}: ${{formatPrice .Price}}
{{end}}{{template "text_footer" .}}{{end}}`+"`"+`
	stdText := template.Must(template.New("t").Funcs(template.FuncMap{
		"formatPrice": func(c int64) string { return string(formatPrice(nil, c)) },
	}).Parse(rawText))
	var wantText bytes.Buffer
	if err := stdText.ExecuteTemplate(&wantText, "order_text", data); err != nil {
		t.Fatal(err)
	}

	gotText := tpl.RenderString(OrderText, data)
	if gotText != wantText.String() {
		t.Fatalf("Text mismatch:\ngot:  %q\nwant: %q", gotText, wantText.String())
	}
}
`)
	runGoTest(t, dir)

	// Rename shared model OrderMail -> OrderNotice while old templates_gen.go is
	// still on disk: single-run generation must not deadlock on old generated code.
	writeFile(t, filepath.Join(mailDir, "types.go"), `package mail

import (
	"strconv"

	"github.com/levmv/tpl"
)

type OrderLine struct {
	Name  string
	Price int64
}

type OrderNotice struct {
	Number string
	Buyer  string
	Paid   bool
	Note   []byte
	Lines  []OrderLine
}

func formatPrice(dst tpl.Scratch, cents int64) []byte {
	dst = strconv.AppendInt(dst, cents/100, 10)
	dst = append(dst, '.')
	rem := cents % 100
	if rem < 10 {
		dst = append(dst, '0')
	}
	return strconv.AppendInt(dst, rem, 10)
}
`)
	writeFile(t, filepath.Join(mailDir, "tpl/order.html.tmpl"), `{{define "order_html"}}{{/* @data *OrderNotice */}}`+
		`<h1>Order #{{.Number}}</h1><p>Buyer: {{.Buyer}}</p>{{template "html_footer" .}}{{end}}`)
	writeFile(t, filepath.Join(mailDir, "tpl/order.text.tmpl"), `{{define "order_text"}}{{/* @data *OrderNotice */}}`+
		`Order #{{.Number}}: {{.Buyer}}`+"\n"+`{{template "text_footer" .}}{{end}}`)
	// Update test file to reference OrderNotice before running go test.
	writeFile(t, filepath.Join(mailDir, "mail_test.go"), `package mail

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestRenamedModel(t *testing.T) {
	d := &OrderNotice{Number: "B-2", Buyer: "A & B"}
	if got := tpl.RenderString(OrderHtml, d); got != "<h1>Order #B-2</h1><p>Buyer: A &amp; B</p><p>Order #B-2 for A &amp; B</p>" {
		t.Fatalf("HTML = %q", got)
	}
	if got := tpl.RenderString(OrderText, d); got != "Order #B-2: A & B\n-- Order #B-2 for A & B" {
		t.Fatalf("Text = %q", got)
	}
}
`)

	if _, err := compiler.Run(cfg); err != nil {
		t.Fatalf("compiler.Run after shared model rename failed: %v", err)
	}
	runGoTest(t, dir)
}

func TestTextMode_TextOnlyDoesNotLoadDefaultHTML(t *testing.T) {
	dir := setupTempModule(t, "example.test/rsspkg", map[string]string{
		"rss/types.go": `package rss

import (
	"bytes"
	"encoding/xml"
	"strconv"

	"github.com/levmv/tpl"
)

type Entry struct {
	Title string
	Link  string
	ID    int64
}

type FeedView struct {
	Title   string
	Entries []Entry
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func entryGUID(dst tpl.Scratch, id int64) []byte {
	dst = append(dst, "urn:item:"...)
	return strconv.AppendInt(dst, id, 10)
}
`,
		// Broken HTML file in default ./templates dir must NOT be loaded when only -text is set.
		"rss/templates/ignored.html": `<script>{{.Bad}}</script>`,
		"rss/feeds/feed.xml": `{{/* @data *FeedView */}}<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>{{xmlEsc .Title}}</title>{{range .Entries}}<item><guid>{{entryGUID .ID}}</guid><title>{{xmlEsc .Title}}</title><link>{{xmlEsc .Link}}</link></item>{{end}}</channel></rss>`,
	})

	rssDir := filepath.Join(dir, "rss")
	if _, err := compiler.Run(compiler.Config{
		WorkDir: rssDir,
		Text:    []string{"feeds"},
		Out:     "rss_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run text-only: %v", err)
	}

	writeFile(t, filepath.Join(rssDir, "rss_test.go"), `package rss

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestRSSFeed(t *testing.T) {
	got := tpl.RenderString(Feed, &FeedView{
		Title: "News & Notes",
		Entries: []Entry{
			{ID: 7, Title: "A < B", Link: "https://example.test/?a=1&b=2"},
		},
	})
	want := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<rss version=\"2.0\"><channel><title>News &amp; Notes</title>" +
		"<item><guid>urn:item:7</guid><title>A &lt; B</title><link>https://example.test/?a=1&amp;b=2</link></item>" +
		"</channel></rss>"
	if got != want {
		t.Fatalf("RSS mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}
`)
	runGoTest(t, dir)
}

func TestTextMode_Errors(t *testing.T) {
	dir := setupTempModule(t, "example.test/texterrs", map[string]string{
		"views/types.go": `package views

import (
	"html/template"

	"github.com/levmv/tpl"
)

type View struct {
	Title   string
	Body    tpl.HTML
	RawBody tpl.HTMLBytes
	StdHTML template.HTML
	Payload tpl.JSON
}
`,
	})
	viewsDir := filepath.Join(dir, "views")

	// 1. Overlapping file matched by both -templates and -text.
	writeFile(t, filepath.Join(viewsDir, "shared.tmpl"), `{{/* @data *View */}}{{.Title}}`)
	_, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"shared.tmpl"},
		Text:      []string{"shared.tmpl"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), "matched by both -templates (HTML) and -text") {
		t.Fatalf("expected overlap error, got: %v", err)
	}

	// 2. HTML calling text partial.
	writeFile(t, filepath.Join(viewsDir, "page.html"), `{{/* @data *View */}}<div>{{template "txt_part" .}}</div>`)
	writeFile(t, filepath.Join(viewsDir, "part.txt"), `{{define "txt_part"}}{{.Title}}{{end}}`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Text:      []string{"part.txt"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `cannot call text template "txt_part" from html template`) {
		t.Fatalf("expected cross-mode HTML->text error, got: %v", err)
	}

	// 3. Text calling HTML partial.
	writeFile(t, filepath.Join(viewsDir, "part.html"), `{{define "html_part"}}<span>{{.Title}}</span>{{end}}`)
	writeFile(t, filepath.Join(viewsDir, "page.txt"), `{{/* @data *View */}}{{template "html_part" .}}`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"part.html"},
		Text:      []string{"page.txt"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `cannot call html template "html_part" from text template`) {
		t.Fatalf("expected cross-mode text->HTML error, got: %v", err)
	}

	// 4. Forbidden HTML/JSON types and int overflow inside text templates.
	textCases := []struct {
		name    string
		tpl     string
		wantSub string
	}{
		{"tpl_html", `{{/* @data *View */}}{{.Body}}`, "cannot be rendered in a text template"},
		{"tpl_html_bytes", `{{/* @data *View */}}{{.RawBody}}`, "cannot be rendered in a text template"},
		{"stdlib_html", `{{/* @data *View */}}{{.StdHTML}}`, "cannot be rendered in a text template"},
		{"tpl_json", `{{/* @data *View */}}{{.Payload}}`, `inside <script type="application/json">`},
		{"int_overflow", `{{/* @data *View */}}{{9223372036854775808}}`, "overflows int"},
	}
	for _, tc := range textCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(viewsDir, "bad.txt")
			writeFile(t, p, tc.tpl)
			_, err := compiler.Compile(compiler.Config{
				WorkDir: viewsDir,
				Text:    []string{p},
				Out:     "templates_gen.go",
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}

	// 5. Function name collision between HTML and text entrypoints (order.html vs order.txt).
	writeFile(t, filepath.Join(viewsDir, "order.html"), `{{/* @data *View */}}<p>{{.Title}}</p>`)
	writeFile(t, filepath.Join(viewsDir, "order.txt"), `{{/* @data *View */}}{{.Title}}`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"order.html"},
		Text:      []string{"order.txt"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `generated function name "Order" conflicts`) {
		t.Fatalf("expected Go func name collision error, got: %v", err)
	}
}

func TestTrustedTypeBoundaryIsolation(t *testing.T) {
	dir := setupTempModule(t, "example.test/trust", map[string]string{
		"views/types.go": `package views

import (
	"fmt"

	"github.com/levmv/tpl"
)

type AliasHTMLBytes = tpl.HTMLBytes
type PlainText []byte

type View struct {
	Safe      tpl.HTMLBytes
	AliasSafe AliasHTMLBytes
	SafeHTML  tpl.HTML
	Plain     []byte
	PlainNamed PlainText
	Many      [][]byte
	ManySafe  []tpl.HTMLBytes
}

func identity(b tpl.HTMLBytes) tpl.HTMLBytes { return b }
func plainHelper(b []byte) string            { return string(b) }
func htmlHelper(h tpl.HTML) tpl.HTML         { return h }
func anyHelper(v any) string                 { return fmt.Sprint(v) }
func scratchSafe(dst tpl.Scratch, s string) tpl.HTMLBytes {
	dst = append(dst, "<em>"...)
	dst = append(dst, s...)
	dst = append(dst, "</em>"...)
	return tpl.HTMLBytes(dst)
}
`,
		// Valid cases: Go type alias of tpl.HTMLBytes, non-trusted []byte <-> PlainText,
		// eq comparison against untyped "", Scratch returning tpl.HTMLBytes, and any param.
		"views/ok.html": `{{define "safe_part"}}{{.}}{{end}}` +
			`{{define "plain_part"}}{{.}}{{end}}` +
			`{{define "ok"}}{{/* @data *View */}}` +
			`{{template "safe_part" .Safe}}|{{template "safe_part" .AliasSafe}}|` +
			`{{template "plain_part" .Plain}}|{{template "plain_part" .PlainNamed}}|` +
			`{{$s := .Safe}}{{$s = .AliasSafe}}{{$s}}|` +
			`{{identity .AliasSafe}}|{{if ne .SafeHTML ""}}{{.SafeHTML}}{{end}}|` +
			`{{scratchSafe "ok"}}|{{anyHelper .Safe}}` +
			`{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	outPath := filepath.Join(viewsDir, "templates_gen.go")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"ok.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run ok: %v", err)
	}
	goodBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(viewsDir, "ok_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestTrustOK(t *testing.T) {
	got := tpl.RenderString(Ok, &View{
		Safe:       tpl.HTMLBytes("<b>A</b>"),
		AliasSafe:  AliasHTMLBytes("<i>B</i>"),
		SafeHTML:   tpl.HTML("<u>C</u>"),
		Plain:      []byte("X & Y"),
		PlainNamed: PlainText("P < Q"),
	})
	want := "<b>A</b>|<i>B</i>|X &amp; Y|P &lt; Q|<i>B</i>|<i>B</i>|<u>C</u>|<em>ok</em>|[60 98 62 65 60 47 98 62]"
	if got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}
`)
	runGoTest(t, dir)

	// Every mixed trusted/untrusted case must fail compilation, name both types,
	// and keep the existing valid templates_gen.go untouched on disk.
	badCases := []struct {
		name     string
		html     map[string]string
		text     map[string]string
		wantSubs []string
	}{
		{
			name: "partial_safe_then_plain",
			html: map[string]string{
				"case.html": `{{define "part"}}{{.}}{{end}}{{define "page"}}{{/* @data *View */}}{{template "part" .Safe}} / {{template "part" .Plain}}{{end}}`,
			},
			wantSubs: []string{"tpl.HTMLBytes", "[]byte"},
		},
		{
			name: "partial_plain_then_safe",
			html: map[string]string{
				"case.html": `{{define "part"}}{{.}}{{end}}{{define "page"}}{{/* @data *View */}}{{template "part" .Plain}} / {{template "part" .Safe}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "partial_cross_file_safe_then_plain",
			html: map[string]string{
				"a.html": `{{define "part"}}{{.}}{{end}}{{define "pa"}}{{/* @data *View */}}{{template "part" .Safe}}{{end}}`,
				"b.html": `{{define "pb"}}{{/* @data *View */}}{{template "part" .Plain}}{{end}}`,
			},
			wantSubs: []string{"tpl.HTMLBytes", "[]byte"},
		},
		{
			name: "partial_cross_file_plain_then_safe",
			html: map[string]string{
				"a.html": `{{define "part"}}{{.}}{{end}}{{define "pa"}}{{/* @data *View */}}{{template "part" .Plain}}{{end}}`,
				"b.html": `{{define "pb"}}{{/* @data *View */}}{{template "part" .Safe}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "text_mode_partial_plain_then_safe",
			text: map[string]string{
				"case.txt": `{{define "part"}}{{.}}{{end}}{{define "page"}}{{/* @data *View */}}{{template "part" .Plain}} / {{template "part" .Safe}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "var_assign_plain_to_safe",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{$x := .Safe}}{{$x = .Plain}}{{$x}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "var_assign_safe_to_plain",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{$x := .Plain}}{{$x = .Safe}}{{$x}}{{end}}`,
			},
			wantSubs: []string{"tpl.HTMLBytes", "[]byte"},
		},
		{
			name: "if_assign_plain_to_safe",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{$x := .Safe}}{{if $x = .Plain}}{{$x}}{{end}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "with_assign_plain_to_safe",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{$x := .Safe}}{{with $x = .Plain}}{{.}}{{end}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "range_assign_plain_to_safe",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{$x := .Safe}}{{range $x = .Many}}{{$x}}{{end}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "range_assign_safe_to_plain",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{$x := .Plain}}{{range $x = .ManySafe}}{{$x}}{{end}}{{end}}`,
			},
			wantSubs: []string{"tpl.HTMLBytes", "[]byte"},
		},
		{
			name: "helper_plain_to_safe",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{identity .Plain}}{{end}}`,
			},
			wantSubs: []string{"[]byte", "tpl.HTMLBytes"},
		},
		{
			name: "helper_safe_to_plain",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{plainHelper .Safe}}{{end}}`,
			},
			wantSubs: []string{"tpl.HTMLBytes", "[]byte"},
		},
		{
			name: "helper_untyped_string_to_tpl_html",
			html: map[string]string{
				"case.html": `{{define "page"}}{{/* @data *View */}}{{htmlHelper "<b>hi</b>"}}{{end}}`,
			},
			wantSubs: []string{"untyped string", "tpl.HTML"},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			caseDir := filepath.Join(viewsDir, "bad_"+tc.name)
			var htmlFiles, textFiles []string
			for rel, body := range tc.html {
				p := filepath.Join(caseDir, rel)
				writeFile(t, p, body)
				htmlFiles = append(htmlFiles, p)
			}
			for rel, body := range tc.text {
				p := filepath.Join(caseDir, rel)
				writeFile(t, p, body)
				textFiles = append(textFiles, p)
			}
			_, err := compiler.Run(compiler.Config{
				WorkDir:   viewsDir,
				Templates: htmlFiles,
				Text:      textFiles,
				Out:       "templates_gen.go",
			})
			if err == nil {
				t.Fatalf("expected error containing %v, got nil", tc.wantSubs)
			}
			for _, sub := range tc.wantSubs {
				if !strings.Contains(err.Error(), sub) {
					t.Fatalf("error = %q, want substring %q", err.Error(), sub)
				}
			}
			afterBytes, readErr := os.ReadFile(outPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(afterBytes) != string(goodBytes) {
				t.Fatal("failed Run modified existing templates_gen.go on disk")
			}
		})
	}
}

func TestRangeSnapshotAndElseScopeMatchesHTMLTemplate(t *testing.T) {
	dir := setupTempModule(t, "example.test/rangesnapshot", map[string]string{
		"views/types.go": `package views

type Row struct{ Name string }

type View struct {
	Title    string
	Rows     []Row
	Other    []Row
	Arr      [2]Row
	OtherArr [2]Row
	Fallback Row
}
`,
		"views/cases.html": "" +
			`{{define "reassign_slice"}}{{/* @data *View */}}{{$items := .Rows}}{{range $items}}{{.Name}}{{$items = $.Other}}{{end}}{{end}}` +
			`{{define "reassign_slice_assign"}}{{/* @data *View */}}{{$items := .Rows}}{{$r := .Fallback}}{{range $r = $items}}{{.Name}}{{$items = $.Other}}{{end}}{{end}}` +
			`{{define "reassign_array"}}{{/* @data *View */}}{{$arr := .Arr}}{{range $arr}}{{.Name}}{{$arr = $.OtherArr}}{{end}}{{end}}` +
			`{{define "else_shadow_var"}}{{/* @data *View */}}{{$x := .Title}}{{range $x := .Rows}}{{.Name}}{{else}}[{{len $x}}]{{end}}{{end}}` +
			`{{define "else_header_var"}}{{/* @data *View */}}{{range $x := .Rows}}{{.Name}}{{else}}[{{len $x}}]{{end}}{{end}}` +
			`{{define "else_two_header_vars"}}{{/* @data *View */}}{{range $i, $x := .Rows}}{{.Name}}{{else}}[{{len $i}}/{{len $x}}]{{end}}{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"cases.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"cases.html"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "range_test.go"), `package views

import (
	"bytes"
	"html/template"
	"testing"

	"github.com/levmv/tpl"
)

func TestRangeCasesMatchStdlib(t *testing.T) {
	raw := "" +
		`+"`"+`{{define "reassign_slice"}}{{$items := .Rows}}{{range $items}}{{.Name}}{{$items = $.Other}}{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "reassign_slice_assign"}}{{$items := .Rows}}{{$r := .Fallback}}{{range $r = $items}}{{.Name}}{{$items = $.Other}}{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "reassign_array"}}{{$arr := .Arr}}{{range $arr}}{{.Name}}{{$arr = $.OtherArr}}{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "else_shadow_var"}}{{$x := .Title}}{{range $x := .Rows}}{{.Name}}{{else}}[{{len $x}}]{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "else_header_var"}}{{range $x := .Rows}}{{.Name}}{{else}}[{{len $x}}]{{end}}{{end}}`+"`"+` +
		`+"`"+`{{define "else_two_header_vars"}}{{range $i, $x := .Rows}}{{.Name}}{{else}}[{{len $i}}/{{len $x}}]{{end}}{{end}}`+"`"+`

	tmpl := template.Must(template.New("cases").Parse(raw))

	dWithOther := &View{
		Title:    "more",
		Rows:     []Row{{Name: "A"}, {Name: "B"}},
		Other:    []Row{{Name: "X"}, {Name: "Y"}},
		Arr:      [2]Row{{Name: "A"}, {Name: "B"}},
		OtherArr: [2]Row{{Name: "X"}, {Name: "Y"}},
		Fallback: Row{Name: "F"},
	}
	dNilOther := &View{
		Title:    "more",
		Rows:     []Row{{Name: "A"}, {Name: "B"}},
		Other:    nil,
		Fallback: Row{Name: "F"},
	}
	dEmpty := &View{
		Title: "more",
		Rows:  nil,
	}

	checks := []struct {
		name string
		fn   func(*tpl.Writer, *View)
		data *View
		want string
	}{
		{"reassign_slice", ReassignSlice, dWithOther, "AB"},
		{"reassign_slice", ReassignSlice, dNilOther, "AB"},
		{"reassign_slice_assign", ReassignSliceAssign, dWithOther, "AB"},
		{"reassign_slice_assign", ReassignSliceAssign, dNilOther, "AB"},
		{"reassign_array", ReassignArray, dWithOther, "AB"},
		{"else_shadow_var", ElseShadowVar, dEmpty, "[0]"},
		{"else_header_var", ElseHeaderVar, dEmpty, "[0]"},
		{"else_two_header_vars", ElseTwoHeaderVars, dEmpty, "[0/0]"},
	}

	for _, tc := range checks {
		var std bytes.Buffer
		if err := tmpl.ExecuteTemplate(&std, tc.name, tc.data); err != nil {
			t.Fatalf("%s stdlib execute: %v", tc.name, err)
		}
		got := tpl.RenderString(tc.fn, tc.data)
		if got != std.String() || got != tc.want {
			t.Fatalf("%s: tpl=%q, stdlib=%q, want=%q", tc.name, got, std.String(), tc.want)
		}
	}
}
`)
	runGoTest(t, dir)
}

func TestGeneratedGoNamingCollisionsAndUnicode(t *testing.T) {
	dir := setupTempModule(t, "example.test/naming", map[string]string{
		"views/types.go": `package views

// Local type named "tpl" must not collide with the runtime import alias.
type tpl struct{}

type View struct {
	Title string
	Dummy tpl
}
`,
		"views/page.html": `{{define "item"}}<span>{{.Title}}</span>{{end}}` +
			`{{define "page"}}{{/* @data *View */}}{{$renderItem := .Title}}{{$renderItem}}|{{template "item" .}}{{end}}`,
		"views/404.html":   `{{/* @data *View */}}{{/* @func Error404 */}}<h1>404 {{.Title}}</h1>`,
		"views/письмо.txt": `{{/* @data *View */}}Привет, {{.Title}}!`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html", "404.html"},
		Text:      []string{"письмо.txt"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run naming: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html", "404.html"},
		Text:      []string{"письмо.txt"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check naming: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "naming_test.go"), `package views

import (
	"testing"

	gotpl "github.com/levmv/tpl"
)

func TestNamingCompilesAndRuns(t *testing.T) {
	v := &View{Title: "OK"}
	if got := gotpl.RenderString(Page, v); got != "OK|<span>OK</span>" {
		t.Fatalf("Page = %q", got)
	}
	if got := gotpl.RenderString(Error404, v); got != "<h1>404 OK</h1>" {
		t.Fatalf("Error404 = %q", got)
	}
	if got := gotpl.RenderString(Письмо, v); got != "Привет, OK!" {
		t.Fatalf("Письмо = %q", got)
	}
}
`)
	runGoTest(t, dir)

	// Negative 1: @func init without -recv.
	writeFile(t, filepath.Join(viewsDir, "bad_init.html"), `{{/* @data *View */}}{{/* @func init */}}<h1>{{.Title}}</h1>`)
	_, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"bad_init.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `generated function name "init" is reserved in Go`) {
		t.Fatalf("expected reserved init error, got: %v", err)
	}

	// Negative 2: numeric filename 404_raw.html (404.html without @func) -> clean template diagnostic.
	writeFile(t, filepath.Join(viewsDir, "404_bare", "404.html"), `{{/* @data *View */}}<h1>Not found</h1>`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{filepath.Join(viewsDir, "404_bare", "404.html")},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `cannot derive valid Go identifier "404"`) || !strings.Contains(err.Error(), "@func Page404") {
		t.Fatalf("expected invalid derived identifier diagnostic for 404.html, got: %v", err)
	}
}

func TestPreReleaseEdgeCases(t *testing.T) {
	dir := setupTempModule(t, "example.test/prerelease", map[string]string{
		"views/types.go": `package views

import "github.com/levmv/tpl"

type Row struct{ Name string }
type RowPtr = *Row
type JSONPtr = *tpl.JSON

type View struct {
	Title      string
	Rows, More []Row
	Tags       []string
	Flag       bool
	Payload    JSONPtr
}

func rowLabel(r RowPtr) string { return "[" + r.Name + "]" }
func genericFn[T any]() string { return "gen" }
`,
		"views/ok.html": `{{define "row_alias"}}{{/* @data RowPtr */}}<b>{{.Name}}</b>{{end}}` +
			`{{define "ok"}}{{/* @data *View */}}` +
			`{{range .Rows}}{{rowLabel .}}{{template "row_alias" .}}{{end}}` +
			`{{if (or .Flag .Title)}}<i>or-ok</i>{{end}}` +
			`{{if (and .Flag .Title)}}<i>and-ok</i>{{end}}` +
			`{{$x := .Title}}{{range $x = .Tags}}{{.}}{{else}}[{{len $x}}]{{end}}={{$x}}` +
			`|{{range $i, $v := .Rows}}{{.Name}}{{else}}{{$i = .More}}{{len $v}}{{end}}` +
			`|<svg><use href="/icons/{{.Title}}.svg" /><use xlink:href="/icons/{{.Title}}.svg" /><use href="#{{.Title}}" /><use xlink:href="#{{.Title}}" /></svg>` +
			`<script type="application/json">{{.Payload}}</script>` +
			`{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"ok.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run ok: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "ok_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestPreReleaseOK(t *testing.T) {
	j, err := tpl.MarshalJSON(map[string]int{"n": 1})
	if err != nil {
		t.Fatal(err)
	}
	got := tpl.RenderString(Ok, &View{
		Title:   "a/b c",
		Rows:    nil,
		More:    []Row{{Name: "X"}, {Name: "Y"}},
		Tags:    nil,
		Flag:    true,
		Payload: &j,
	})
	want := `+"`"+`<i>or-ok</i><i>and-ok</i>[5]=a/b c|0|<svg><use href="/icons/a%2Fb%20c.svg" /><use xlink:href="/icons/a%2Fb%20c.svg" /><use href="#a/b%20c" /><use xlink:href="#a/b%20c" /></svg><script type="application/json">{"n":1}</script>`+"`"+`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}

	// Non-empty rows exercise RowPtr alias helper and partial.
	got2 := tpl.RenderString(Ok, &View{
		Title:   "hi",
		Rows:    []Row{{Name: "R1"}},
		Flag:    false,
		Payload: &j,
	})
	if wantPrefix := "[R1]<b>R1</b><i>or-ok</i>"; len(got2) < len(wantPrefix) || got2[:len(wantPrefix)] != wantPrefix {
		t.Fatalf("got2 = %q, want prefix %q", got2, wantPrefix)
	}
}
`)
	runGoTest(t, dir)

	// Negative diagnostics: nested assignments, $ redeclaration, generic func, @func len.
	negCases := []struct {
		name    string
		tpl     string
		wantSub string
	}{
		{
			name:    "nested_assign_in_expr",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$x := .Title}}{{if eq ($x = "B") "B"}}{{$x}}{{end}}{{end}}`,
			wantSub: "not supported inside a parenthesized expression",
		},
		{
			name:    "nested_decl_in_bool_pipe",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{if ($x := .Title)}}y{{end}}{{end}}`,
			wantSub: "not supported inside a parenthesized expression",
		},
		{
			name:    "assign_in_template_arg",
			tpl:     `{{define "card"}}{{.}}{{end}}{{define "bad"}}{{/* @data *View */}}{{$x := "B"}}{{template "card" $x = .Title}}{{end}}`,
			wantSub: "not supported in {{template}} argument",
		},
		{
			name:    "redeclare_root_dollar",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{$ := .Title}}{{if $}}t{{end}}{{end}}`,
			wantSub: "cannot declare or assign root variable $",
		},
		{
			name:    "assign_root_dollar_in_if",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{if $ = .Title}}t{{end}}{{end}}`,
			wantSub: "cannot declare or assign root variable $",
		},
		{
			name:    "generic_helper_call",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{genericFn}}{{end}}`,
			wantSub: `generic function "genericFn" cannot be called from templates`,
		},
		{
			name:    "func_shadows_predeclared_len",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{/* @func len */}}{{len .Title}}{{end}}`,
			wantSub: `conflicts with predeclared Go identifier`,
		},
	}

	for _, tc := range negCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(viewsDir, "neg_"+tc.name+".html")
			writeFile(t, p, tc.tpl)
			_, err := compiler.Compile(compiler.Config{
				WorkDir:   viewsDir,
				Templates: []string{p},
				Out:       "templates_gen.go",
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}

	// Output safety: non-.go -out, -out matching input, and existing handwritten .go file.
	samplePath := filepath.Join(viewsDir, "sample.html")
	writeFile(t, samplePath, `{{/* @data *View */}}<h1>{{.Title}}</h1>`)
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"sample.html"},
		Out:       "sample.html",
	}); err == nil || !strings.Contains(err.Error(), "must have a .go extension") {
		t.Fatalf("expected .go extension error, got: %v", err)
	}
	if b, _ := os.ReadFile(samplePath); !strings.Contains(string(b), "<h1>{{.Title}}</h1>") {
		t.Fatal("sample.html was overwritten")
	}

	// -text input with .go extension matching -out must also be refused.
	textGoPath := filepath.Join(viewsDir, "in_tpl.go")
	writeFile(t, textGoPath, `{{/* @data *View */}}{{.Title}}`)
	if _, err := compiler.Run(compiler.Config{
		WorkDir: viewsDir,
		Text:    []string{"in_tpl.go"},
		Out:     "in_tpl.go",
	}); err == nil || !strings.Contains(err.Error(), "conflicts with input template file") {
		t.Fatalf("expected input conflict error, got: %v", err)
	}
	_ = os.Remove(textGoPath)

	// Existing handwritten .go file must not be overwritten.
	handwrittenPath := filepath.Join(viewsDir, "page.go")
	handwrittenSrc := "package views\n\nfunc Handwritten() {}\n"
	writeFile(t, handwrittenPath, handwrittenSrc)
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"sample.html"},
		Out:       "page.go",
	}); err == nil || !strings.Contains(err.Error(), "refusing to overwrite non-generated file") {
		t.Fatalf("expected non-generated overwrite guard error, got: %v", err)
	}
	if b, _ := os.ReadFile(handwrittenPath); string(b) != handwrittenSrc {
		t.Fatal("handwritten page.go was overwritten")
	}
	_ = os.Remove(handwrittenPath)

	// Invalid -recv type ("t string").
	if _, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"sample.html"},
		Recv:      "t string",
		Out:       "templates_gen.go",
	}); err == nil || !strings.Contains(err.Error(), "must be a defined type") {
		t.Fatalf("expected invalid -recv type error, got: %v", err)
	}
}

func TestReceiverShadowsPackageHelperAndPkgVarHint(t *testing.T) {
	dir := setupTempModule(t, "example.test/recvshadow", map[string]string{
		"views/types.go": `package views

type Templates struct{}
type View struct{ Title string }

func t(s string) string { return "tr:" + s }
`,
		"views/page.html": `{{/* @data *View */}}<p>{{t .Title}}</p>`,
	})
	viewsDir := filepath.Join(dir, "views")
	_, err := compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), `package helper "t" is shadowed by receiver name "t"`) {
		t.Fatalf("expected receiver shadowing helper error, got: %v", err)
	}

	// Package-level var referencing generated renderer yields helpful hint on re-gen.
	writeFile(t, filepath.Join(viewsDir, "ref.go"), "package views\n\nvar Render = Page\n")
	writeFile(t, filepath.Join(viewsDir, "page.html"), `{{/* @data *View */}}<p>{{.Title}}</p>`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), "undefined: Page") || !strings.Contains(err.Error(), "move the reference inside a function body") {
		t.Fatalf("expected helpful package-var hint, got: %v", err)
	}
}

func TestGo126NewExprCodegen(t *testing.T) {
	dir := setupTempModule(t, "example.test/newexpr", map[string]string{
		"views/types.go": `package views

type Item struct{ Name string }
type View struct {
	Items []Item
	Flag  bool
}

func makeItem(name string) Item { return Item{Name: name} }
func itemTag(it *Item) string   { return "<" + it.Name + ">" }
`,
		"views/page.html": `{{define "sub"}}<span>{{.Name}}</span>{{end}}` +
			`{{define "page"}}{{/* @data *View */}}` +
			`{{template "sub" (makeItem "one")}}` +
			`|{{itemTag (makeItem "two")}}` +
			`{{range $r := .Items}}{{$r = makeItem "three"}}{{.Name}}/{{$r.Name}}{{end}}{{end}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	out, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("compiler.Run: %v", err)
	}
	src := string(out.Source)
	for _, want := range []string{
		`renderSub(tw, new(makeItem("one")))`,
		`tw.HTML(itemTag(new(makeItem("two"))))`,
		`r = new(makeItem("three"))`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("missing %q in generated source:\n%s", want, src)
		}
	}

	writeFile(t, filepath.Join(viewsDir, "page_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestNewExprRun(t *testing.T) {
	got := tpl.RenderString(Page, &View{Items: []Item{{Name: "orig"}}})
	want := "<span>one</span>|&lt;two&gt;orig/three"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
`)
	runGoTest(t, dir)
}

func TestBuiltinNewShadowingAndEmbeddedPointerAddressability(t *testing.T) {
	// 1. Package defining func new(...) still compiles templates that don't need new(expr),
	//    and reports a targeted diagnostic when new(expr) would be generated.
	dirNew := setupTempModule(t, "example.test/shadownew", map[string]string{
		"views/types.go": `package views

type Templates struct{}
type Row struct{ Name string }
type View struct{ Rows []Row }

func makeRow(s string) Row { return Row{Name: s} }
func new(r Row) *Row       { return &Row{Name: "DIFFERENT"} }
func ptrName(r *Row) string { return r.Name }
`,
		"views/safe.html": `{{define "row"}}{{.Name}}{{end}}{{define "safe"}}{{/* @data *View */}}{{range .Rows}}{{template "row" .}}{{end}}{{end}}`,
	})
	viewsNew := filepath.Join(dirNew, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsNew,
		Templates: []string{"safe.html"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("package with unused func new should compile: %v", err)
	}

	shadowCases := []struct {
		name    string
		tpl     string
		recv    string
		wantSub string
	}{
		{
			name:    "template_arg_pkg_new",
			tpl:     `{{define "row"}}{{.Name}}{{end}}{{define "bad"}}{{/* @data *View */}}{{template "row" (makeRow "ok")}}{{end}}`,
			wantSub: `builtin "new" is shadowed in package views`,
		},
		{
			name:    "helper_arg_pkg_new",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{ptrName (makeRow "ok")}}{{end}}`,
			wantSub: `builtin "new" is shadowed in package views`,
		},
		{
			name:    "range_assign_pkg_new",
			tpl:     `{{define "bad"}}{{/* @data *View */}}{{range $r := .Rows}}{{$r = makeRow "ok"}}{{$r.Name}}{{end}}{{end}}`,
			wantSub: `builtin "new" is shadowed in package views`,
		},
		{
			name:    "receiver_named_new",
			tpl:     `{{define "row"}}{{.Name}}{{end}}{{define "bad"}}{{/* @data *View */}}{{template "row" (makeRow "ok")}}{{end}}`,
			recv:    "new *Templates",
			wantSub: `builtin "new" is shadowed by receiver name "new"`,
		},
	}
	for _, tc := range shadowCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(viewsNew, "case_"+tc.name+".html")
			writeFile(t, p, tc.tpl)
			_, err := compiler.Compile(compiler.Config{
				WorkDir:   viewsNew,
				Templates: []string{p},
				Recv:      tc.recv,
				Out:       "templates_gen.go",
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}

	// 2. Embedded pointer field (*Inner) is addressable via sel.Indirect(),
	//    while embedded value field (Inner) on a non-addressable return stays non-addressable.
	dirEmb := setupTempModule(t, "example.test/embaddr", map[string]string{
		"views/types.go": `package views

type Row struct{ Name string }
func (r *Row) Text() string { return r.Name }

type Inner struct{ Item Row }
type OuterPtr struct{ *Inner }
type OuterVal struct{ Inner }

var Shared = OuterPtr{&Inner{Row{Name: "OK"}}}

func outerPtr() OuterPtr { return Shared }
func outerVal() OuterVal { return OuterVal{Inner{Row{Name: "COPY"}}} }
func isShared(r *Row) bool { return r == &Shared.Item }

type View struct{}
`,
		"views/ok.html": `{{/* @data *View */}}{{isShared (outerPtr).Item}}|{{(outerPtr).Item.Text}}|{{isShared (outerVal).Item}}`,
	})
	viewsEmb := filepath.Join(dirEmb, "views")
	out, err := compiler.Run(compiler.Config{
		WorkDir:   viewsEmb,
		Templates: []string{"ok.html"},
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("compiler.Run embaddr: %v", err)
	}
	src := string(out.Source)
	for _, want := range []string{
		"isShared(&outerPtr().Item)",
		"outerPtr().Item.Text()",
		"isShared(new(outerVal().Item))",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("missing %q in generated source:\n%s", want, src)
		}
	}
	writeFile(t, filepath.Join(viewsEmb, "ok_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestEmbeddedPointerAddressability(t *testing.T) {
	if got := tpl.RenderString(Ok, &View{}); got != "true|OK|false" {
		t.Fatalf("got %q, want %q", got, "true|OK|false")
	}
}
`)
	runGoTest(t, dirEmb)

	// Embedded value field on non-addressable return still rejects pointer-receiver method.
	writeFile(t, filepath.Join(viewsEmb, "bad_val.html"), `{{/* @data *View */}}{{(outerVal).Item.Text}}`)
	_, err = compiler.Compile(compiler.Config{
		WorkDir:   viewsEmb,
		Templates: []string{"bad_val.html"},
		Out:       "templates_gen.go",
	})
	if err == nil || !strings.Contains(err.Error(), "cannot call pointer-receiver method Text on non-addressable") {
		t.Fatalf("expected non-addressable method error for embedded value, got: %v", err)
	}
}

func TestScalarPointerOutput(t *testing.T) {
	dir := setupTempModule(t, "example.test/scalarptr", map[string]string{
		"views/types.go": `package views

import (
	"fmt"
	"html/template"

	"github.com/levmv/tpl"
)

type YearNum int
type YearPtr *YearNum
type SafeHTMLPtr *tpl.HTML
type SlugStr string
type OptInt = *int
type IntAlias = int
type Row struct{ Name string }

type View struct {
	Year      *int
	OptYear   OptInt
	NamedYear *YearNum
	DefPtr    YearPtr
	AliasInt  *IntAlias
	Count     *uint32
	Lat       *float64
	Flag      *bool
	Title     *string
	Slug      *SlugStr
	URL       *string
	RetinaURL *string
	Width     *int
	Payload   *tpl.JSON

	// Disallowed pointer targets for direct output:
	HTMLPtr      *tpl.HTML
	DefHTMLPtr   SafeHTMLPtr
	HTMLBytesPtr *tpl.HTMLBytes
	StdHTMLPtr   *template.HTML
	BytesPtr     *[]byte
	RowPtr       *Row
	DoublePtr    **int

	nextCalls int
}

func (v *View) NextYear() *int {
	v.nextCalls++
	return v.Year
}

func fmtPtr(n *int) string {
	if n == nil {
		return "none"
	}
	return fmt.Sprintf("#%d", *n)
}
`,
		"views/page.html": `{{/* @data *View */}}` +
			`<input value="{{.Year}}">` +
			`<span>{{with .Year}}{{.}}{{else}}—{{end}}</span>` +
			`<span>{{with .Year}}{{fmtPtr .}}{{end}}</span>` +
			`<span>{{with .Flag}}{{.}}{{end}}</span>` +
			`<p>{{.OptYear}}|{{.NamedYear}}|{{.DefPtr}}|{{.AliasInt}}|{{.Count}}|{{.Title}}|{{.NextYear}}</p>` +
			`<a href="/posts/{{.Slug}}?lat={{.Lat}}#{{.Title}}">l</a>` +
			`<a href="{{.URL}}">u</a>` +
			`<img srcset="{{.RetinaURL}} 2x">` +
			`<div style="max-width: {{.Width}}px"></div>` +
			`<script type="application/json">{{.Payload}}</script>`,
		"views/note.txt": `{{/* @data *View */}}year={{.Year}} title={{.Title}} flag={{.Flag}} lat={{.Lat}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Text:      []string{"note.txt"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run scalarptr: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"page.html"},
		Text:      []string{"note.txt"},
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check scalarptr: %v", err)
	}

	writeFile(t, filepath.Join(viewsDir, "scalarptr_test.go"), `package views

import (
	"bytes"
	"testing"

	"github.com/levmv/tpl"
)

func TestScalarPtrRender(t *testing.T) {
	// 1. All nil: empty strings everywhere except srcset (#ZgotmplZ) and *tpl.JSON (null).
	nilView := &View{}
	gotNil := tpl.RenderString(Page, nilView)
	wantNil := `+"`"+`<input value=""><span>—</span><span></span><span></span><p>||||||</p><a href="/posts/?lat=#">l</a><a href="">u</a><img srcset="#ZgotmplZ 2x"><div style="max-width: px"></div><script type="application/json">null</script>`+"`"+`
	if gotNil != wantNil {
		t.Fatalf("nil HTML:\ngot:  %s\nwant: %s", gotNil, wantNil)
	}
	if nilView.nextCalls != 1 {
		t.Fatalf("NextYear called %d times on nil, want 1", nilView.nextCalls)
	}
	if got := tpl.RenderString(Note, nilView); got != "year= title= flag= lat=" {
		t.Fatalf("nil text = %q", got)
	}

	// 2. Non-nil zero values: &0 and &false render "0" and "false", with opens branch.
	zeroInt := 0
	zeroYear := YearNum(0)
	zeroAlias := IntAlias(0)
	zeroUint := uint32(0)
	zeroLat := 0.0
	falseFlag := false
	emptyStr := ""
	zeroView := &View{
		Year:      &zeroInt,
		OptYear:   &zeroInt,
		NamedYear: &zeroYear,
		DefPtr:    YearPtr(&zeroYear),
		AliasInt:  &zeroAlias,
		Count:     &zeroUint,
		Lat:       &zeroLat,
		Flag:      &falseFlag,
		Title:     &emptyStr,
		Width:     &zeroInt,
	}
	gotZero := tpl.RenderString(Page, zeroView)
	wantZero := `+"`"+`<input value="0"><span>0</span><span>#0</span><span>false</span><p>0|0|0|0|0||0</p><a href="/posts/?lat=0#">l</a><a href="">u</a><img srcset="#ZgotmplZ 2x"><div style="max-width: 0px"></div><script type="application/json">null</script>`+"`"+`
	if gotZero != wantZero {
		t.Fatalf("zero HTML:\ngot:  %s\nwant: %s", gotZero, wantZero)
	}
	if zeroView.nextCalls != 1 {
		t.Fatalf("NextYear called %d times on non-nil, want 1", zeroView.nextCalls)
	}
	if got := tpl.RenderString(Note, zeroView); got != "year=0 title= flag=false lat=0" {
		t.Fatalf("zero text = %q", got)
	}

	// 3. Populated values with escaping (HTML, URL path, query float exp, fragment, srcset, JSON).
	year := 2024
	yn := YearNum(2025)
	ai := IntAlias(2026)
	cnt := uint32(7)
	lat := 1e20
	flag := true
	title := "A & B"
	slug := SlugStr("a/b&c")
	u := "https://example.test/?x=1&y=2"
	ret := "/img/r1600x900,q80/p.jpg"
	w := 800
	j, err := tpl.MarshalJSON(map[string]int{"y": 2024})
	if err != nil {
		t.Fatal(err)
	}
	negYear := YearNum(-5)
	full := &View{
		Year:      &year,
		OptYear:   &year,
		NamedYear: &yn,
		DefPtr:    YearPtr(&negYear),
		AliasInt:  &ai,
		Count:     &cnt,
		Lat:       &lat,
		Flag:      &flag,
		Title:     &title,
		Slug:      &slug,
		URL:       &u,
		RetinaURL: &ret,
		Width:     &w,
		Payload:   &j,
	}
	wantFull := `+"`"+`<input value="2024"><span>2024</span><span>#2024</span><span>true</span><p>2024|2025|-5|2026|7|A &amp; B|2024</p><a href="/posts/a%2Fb&amp;c?lat=1e%2B20#A%20&amp;%20B">l</a><a href="https://example.test/?x=1&amp;y=2">u</a><img srcset="/img/r1600x900,q80/p.jpg 2x"><div style="max-width: 800px"></div><script type="application/json">{"y":2024}</script>`+"`"+`
	if got := tpl.RenderString(Page, full); got != wantFull {
		t.Fatalf("full HTML:\ngot:  %s\nwant: %s", got, wantFull)
	}
	var streamBuf bytes.Buffer
	if err := tpl.WriteStream(&streamBuf, Page, full); err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if streamBuf.String() != wantFull {
		t.Fatalf("stream mismatch:\ngot:  %s\nwant: %s", streamBuf.String(), wantFull)
	}
	if got := tpl.RenderString(Note, full); got != "year=2024 title=A & B flag=true lat=1e+20" {
		t.Fatalf("full text = %q", got)
	}
}
`)
	runGoTest(t, dir)

	// Negative cases: disallowed pointer targets and context mismatches.
	badCases := []struct {
		name    string
		isText  bool
		tpl     string
		wantSub string
	}{
		{"ptr_tpl_html", false, `{{/* @data *View */}}<div>{{.HTMLPtr}}</div>`, "cannot render value of type *tpl.HTML directly"},
		{"def_ptr_tpl_html", false, `{{/* @data *View */}}<div>{{.DefHTMLPtr}}</div>`, "cannot render value of type SafeHTMLPtr directly"},
		{"ptr_tpl_htmlbytes", false, `{{/* @data *View */}}<div>{{.HTMLBytesPtr}}</div>`, "cannot render value of type *tpl.HTMLBytes directly"},
		{"ptr_std_html", false, `{{/* @data *View */}}<div>{{.StdHTMLPtr}}</div>`, "cannot render value of type *template.HTML directly"},
		{"ptr_byte_slice", false, `{{/* @data *View */}}<div>{{.BytesPtr}}</div>`, "cannot render value of type *[]byte directly"},
		{"ptr_struct", false, `{{/* @data *View */}}<div>{{.RowPtr}}</div>`, "cannot render value of type *Row directly"},
		{"double_ptr_int", false, `{{/* @data *View */}}<div>{{.DoublePtr}}</div>`, "cannot render value of type **int directly"},
		{"ptr_int_in_url_whole", false, `{{/* @data *View */}}<a href="{{.Year}}">x</a>`, "complete URL attribute requires string or []byte, got *int"},
		{"ptr_int_in_srcset", false, `{{/* @data *View */}}<img srcset="{{.Year}} 2x">`, "srcset URL requires string or []byte, got *int"},
		{"ptr_string_in_style", false, `{{/* @data *View */}}<div style="width: {{.Title}}"></div>`, `only numeric Go types are allowed inside style="...", got *string`},
		{"ptr_int_in_json", false, `{{/* @data *View */}}<script type="application/json">{{.Year}}</script>`, `requires tpl.JSON or *tpl.JSON, got *int`},
		{"ptr_html_in_text", true, `{{/* @data *View */}}{{.HTMLPtr}}`, "cannot render value of type *tpl.HTML directly"},
		{"ptr_bytes_in_text", true, `{{/* @data *View */}}{{.BytesPtr}}`, "cannot render value of type *[]byte directly"},
		{"double_ptr_in_text", true, `{{/* @data *View */}}{{.DoublePtr}}`, "cannot render value of type **int directly"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := compiler.Config{WorkDir: viewsDir, Out: "templates_gen.go"}
			if tc.isText {
				p := filepath.Join(viewsDir, "bad_"+tc.name+".txt")
				writeFile(t, p, tc.tpl)
				cfg.Text = []string{p}
			} else {
				p := filepath.Join(viewsDir, "bad_"+tc.name+".html")
				writeFile(t, p, tc.tpl)
				cfg.Templates = []string{p}
			}
			_, err := compiler.Compile(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func TestLayoutAndContent(t *testing.T) {
	dir := setupTempModule(t, "example.test/layouts", map[string]string{
		"views/types.go": `package views

type Templates struct {
	Site string
}

func (t *Templates) SiteName() string { return t.Site }

// Package helper named "body" to verify layout's body func() parameter renames cleanly.
func body() string { return "pkg-body" }

type BaseData struct {
	Title   string
	ShowAds bool
}

type BannerData struct {
	Heading string
}

type CondData struct {
	Maintenance bool
	Notice      string
}

type HomePage struct {
	Base  BaseData
	Items []string
}

type ArticlePage struct {
	Base BaseData
	Slug string
	Text string
}

type PromoPage struct {
	Banner   BannerData
	PageNote string
}

type StatusPage struct {
	Cond   CondData
	Detail string
}

type FAQPage struct {
	Base     BaseData
	Question string
}

type OtherData struct {
	Code int
}

type MailHeader struct {
	Subject string
}

type OrderMail struct {
	Header MailHeader
	Order  int
}
`,
		"views/templates/base.html": `{{define "base" -}}
{{$hdr := .Title -}}
{{$body := body -}}
<!doctype html>
<html>
<head><title>{{$hdr}} | {{SiteName}}</title></head>
<body data-b="{{$body}}">
{{template "analytics" -}}
<main>{{/* @content */}}{{if .ShowAds}}<aside>ad</aside>{{end}}</main>
<footer>{{$hdr}}</footer>
</body>
</html>
{{- end}}
{{define "analytics"}}<i>m</i>{{end}}
{{define "banner" -}}
{{/* @data *BannerData */ -}}
{{with .Heading}}<section><h1>{{.}}</h1>{{/* @content */}}</section>{{else}}<p>closed</p>{{end}}
{{- end}}
{{define "cond" -}}
{{if .Maintenance}}<p>{{.Notice}}</p>{{else}}<main>{{/* @content */}}</main>{{end}}
{{- end}}
{{define "site/shell" -}}
<div class="shell" data-t="{{.Title}}">{{/* @content */}}</div>
{{- end}}
{{define "unused-layout" -}}
{{/* @data *BaseData */ -}}
<div>unused {{.Title}} {{/* @content */}}</div>
{{- end}}
`,
		"views/templates/admin.html": `<div class="admin">{{/* @content */}}</div>`,
		"views/templates/home.html": `{{/* @data *HomePage */ -}}
{{/* @layout base .Base */ -}}
{{/*
<style>
@media (max-width: 600px) { .x { display: none; } }
</style>
*/ -}}
<ul>{{range .Items}}<li>{{.}}</li>{{end}}</ul>{{- /*
<style>
@media (min-width: 900px) { .y { display: block; } }
</style>
*/}}`,
		"views/templates/article.html": `{{/* @data *ArticlePage */ -}}
{{/* @layout base .Base */ -}}
<a href="/p/{{.Slug}}">{{.Text}}</a>`,
		"views/templates/notfound.html": `{{/* @data *BaseData */ -}}
{{/* @layout base . */ -}}
<p>Not found: {{.Title}}</p>`,
		"views/templates/promo.html": `{{/* @data *PromoPage */ -}}
{{/* @layout banner .Banner */ -}}
<p>{{.PageNote}}/{{$.PageNote}}</p>`,
		"views/templates/status.html": `{{/* @data *StatusPage */ -}}
{{/* @layout cond .Cond */ -}}
<span>{{.Detail}}</span>`,
		"views/templates/dash.html": `{{/* @data none */ -}}
{{/* @layout admin.html */ -}}
<b>ok</b>`,
		"views/templates/pages.html": `{{define "faq" -}}
{{/*
FAQ page
@data *FAQPage
@layout "site/shell"` + "\u00a0" + `.Base
*/ -}}
<p>{{.Question}}</p>
{{- end}}`,
		"views/mail/wrap.txt": `{{define "mail-wrap" -}}
Subject: {{.Subject}}
---
{{/* @content */}}
---
{{- end}}`,
		"views/mail/order.txt": `{{/* @data *OrderMail */ -}}
{{/* @layout mail-wrap .Header */ -}}
Order #{{.Order}}`,
	})

	viewsDir := filepath.Join(dir, "views")
	out, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"templates"},
		Text:      []string{"mail"},
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
	})
	if err != nil {
		t.Fatalf("compiler.Run layouts: %v", err)
	}
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   viewsDir,
		Templates: []string{"templates"},
		Text:      []string{"mail"},
		Recv:      "t *Templates",
		Out:       "templates_gen.go",
		Check:     true,
	}); err != nil {
		t.Fatalf("compiler.Run -check layouts: %v", err)
	}
	genSrc := string(out.Source)
	if strings.Contains(genSrc, "renderUnusedLayout") {
		t.Fatalf("unused layout should not be emitted in generated Go code:\n%s", genSrc)
	}
	if !strings.Contains(genSrc, "_body func()") {
		t.Fatalf("expected renamed _body func() parameter when package has body() helper:\n%s", genSrc)
	}

	writeFile(t, filepath.Join(viewsDir, "layout_test.go"), `package views

import (
	"bytes"
	"testing"

	"github.com/levmv/tpl"
)

func TestLayoutRendering(t *testing.T) {
	v := &Templates{Site: "Demo"}

	home := HomePage{
		Base:  BaseData{Title: "Home & All", ShowAds: true},
		Items: []string{"a", "b<c"},
	}
	wantHome := "<!doctype html>\n<html>\n<head><title>Home &amp; All | Demo</title></head>\n<body data-b=\"pkg-body\">\n<i>m</i><main><ul><li>a</li><li>b&lt;c</li></ul><aside>ad</aside></main>\n<footer>Home &amp; All</footer>\n</body>\n</html>"
	if got := tpl.RenderString(v.Home, &home); got != wantHome {
		t.Fatalf("Home:\ngot:  %q\nwant: %q", got, wantHome)
	}
	var sb bytes.Buffer
	if err := tpl.WriteStream(&sb, v.Home, &home); err != nil {
		t.Fatalf("WriteStream Home: %v", err)
	}
	if sb.String() != wantHome {
		t.Fatalf("WriteStream Home mismatch:\ngot:  %q\nwant: %q", sb.String(), wantHome)
	}

	art := ArticlePage{
		Base: BaseData{Title: "Post", ShowAds: false},
		Slug: "go/1",
		Text: "Read & enjoy",
	}
	wantArt := "<!doctype html>\n<html>\n<head><title>Post | Demo</title></head>\n<body data-b=\"pkg-body\">\n<i>m</i><main><a href=\"/p/go%2F1\">Read &amp; enjoy</a></main>\n<footer>Post</footer>\n</body>\n</html>"
	if got := tpl.RenderString(v.Article, &art); got != wantArt {
		t.Fatalf("Article:\ngot:  %q\nwant: %q", got, wantArt)
	}

	nf := BaseData{Title: "404"}
	wantNF := "<!doctype html>\n<html>\n<head><title>404 | Demo</title></head>\n<body data-b=\"pkg-body\">\n<i>m</i><main><p>Not found: 404</p></main>\n<footer>404</footer>\n</body>\n</html>"
	if got := tpl.RenderString(v.Notfound, &nf); got != wantNF {
		t.Fatalf("Notfound:\ngot:  %q\nwant: %q", got, wantNF)
	}

	// @content inside with: renders page content with page's own . and $ when truthy, skips when falsy.
	promoOn := PromoPage{Banner: BannerData{Heading: "Sale"}, PageNote: "50%"}
	if got := tpl.RenderString(v.Promo, &promoOn); got != "<section><h1>Sale</h1><p>50%/50%</p></section>" {
		t.Fatalf("Promo on = %q", got)
	}
	promoOff := PromoPage{Banner: BannerData{Heading: ""}, PageNote: "hidden"}
	if got := tpl.RenderString(v.Promo, &promoOff); got != "<p>closed</p>" {
		t.Fatalf("Promo off = %q", got)
	}

	// @content inside else branch of if.
	stMaint := StatusPage{Cond: CondData{Maintenance: true, Notice: "Back soon"}, Detail: "ignored"}
	if got := tpl.RenderString(v.Status, &stMaint); got != "<p>Back soon</p>" {
		t.Fatalf("Status maintenance = %q", got)
	}
	stLive := StatusPage{Cond: CondData{Maintenance: false}, Detail: "Live"}
	if got := tpl.RenderString(v.Status, &stLive); got != "<main><span>Live</span></main>" {
		t.Fatalf("Status live = %q", got)
	}

	// Standalone file-root layout with no data + @data none page.
	{
		tw := tpl.Acquire()
		v.Dash(tw)
		got := tw.String()
		tw.Release()
		if got != "<div class=\"admin\"><b>ok</b></div>" {
			t.Fatalf("Dash = %q", got)
		}
	}

	// {{define}} page entrypoint with quoted layout name containing slash.
	faq := FAQPage{Base: BaseData{Title: "FAQ"}, Question: "Why?"}
	if got := tpl.RenderString(v.Faq, &faq); got != "<div class=\"shell\" data-t=\"FAQ\"><p>Why?</p></div>" {
		t.Fatalf("Faq = %q", got)
	}

	// Plain-text layout (verbatim, no HTML escaping).
	mail := OrderMail{Header: MailHeader{Subject: "A & B"}, Order: 42}
	if got := tpl.RenderString(v.Order, &mail); got != "Subject: A & B\n---\nOrder #42\n---" {
		t.Fatalf("Order text = %q", got)
	}
}

func TestLayoutZeroAllocs(t *testing.T) {
	v := &Templates{Site: "Demo"}
	items := []string{"one", "two", "three"}
	tw := tpl.Acquire()
	defer tw.Release()

	// Warm up buffer capacity.
	warm := HomePage{Base: BaseData{Title: "Home", ShowAds: true}, Items: items}
	v.Home(tw, &warm)

	// 1. Model prepared outside loop.
	allocsPre := testing.AllocsPerRun(200, func() {
		tw.Reset()
		v.Home(tw, &warm)
	})
	if allocsPre != 0 {
		t.Fatalf("layout render (preallocated model) = %.1f allocs/run, want 0", allocsPre)
	}

	// 2. Model constructed inside loop (verifies func() closure keeps page struct on stack).
	allocsLoop := testing.AllocsPerRun(200, func() {
		tw.Reset()
		page := HomePage{
			Base:  BaseData{Title: "Home", ShowAds: true},
			Items: items,
		}
		v.Home(tw, &page)
	})
	if allocsLoop != 0 {
		t.Fatalf("layout render (in-loop model) = %.1f allocs/run, want 0", allocsLoop)
	}
}
`)
	runGoTest(t, dir)

	// Verify free-function mode (without -recv) with layouts as well.
	freeDir := setupTempModule(t, "example.test/free_layout", map[string]string{
		"views/types.go": `package views

type Base struct{ Title string }
type IndexPage struct {
	Base Base
	Body string
}
`,
		"views/templates/base.html":  `{{define "base"}}<h1>{{.Title}}</h1>{{/* @content */}}{{end}}`,
		"views/templates/index.html": `{{/* @layout base .Base */}}<p>{{.Body}}</p>`,
		"views/free_test.go": `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestFreeLayout(t *testing.T) {
	p := IndexPage{Base: Base{Title: "Hi"}, Body: "World"}
	if got := tpl.RenderString(Index, &p); got != "<h1>Hi</h1><p>World</p>" {
		t.Fatalf("Index = %q", got)
	}
}
`,
	})
	if _, err := compiler.Run(compiler.Config{
		WorkDir:   filepath.Join(freeDir, "views"),
		Templates: []string{"templates"},
		Out:       "templates_gen.go",
	}); err != nil {
		t.Fatalf("compiler.Run free layout: %v", err)
	}
	runGoTest(t, freeDir)

	// Negative tests for @layout and @content.
	negCases := []struct {
		name      string
		htmlFiles map[string]string
		textFiles map[string]string
		wantSubs  []string
	}{
		{
			name: "missing_layout",
			htmlFiles: map[string]string{
				"p.html": `{{/* @data *HomePage */}}{{/* @layout missing .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`layout template "missing" is not defined`},
		},
		{
			name: "target_not_a_layout",
			htmlFiles: map[string]string{
				"part.html": `{{define "part"}}<p>{{.Title}}</p>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout part .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`template "part" is not a layout`},
		},
		{
			name: "call_layout_with_template",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<div>{{/* @content */}}</div>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{template "base" .Base}}`,
			},
			wantSubs: []string{`layout "base" cannot be called with {{template}}`, `@layout base`},
		},
		{
			name: "content_in_range",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{range .Items}}{{/* @content */}}{{end}}{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base . */}}<p>x</p>`,
			},
			wantSubs: []string{`@content cannot be used inside range`},
		},
		{
			name: "content_in_if_inside_range",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{range .Items}}{{if .}}{{/* @content */}}{{end}}{{end}}{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base . */}}<p>x</p>`,
			},
			wantSubs: []string{`@content cannot be used inside range`},
		},
		{
			name: "content_in_range_else",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{range .Items}}x{{else}}{{/* @content */}}{{end}}{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base . */}}<p>x</p>`,
			},
			wantSubs: []string{`@content cannot be used inside range`},
		},
		{
			name: "duplicate_content_in_branches",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{if .ShowAds}}<a>{{/* @content */}}</a>{{else}}<b>{{/* @content */}}</b>{{end}}{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`duplicate @content marker in layout`},
		},
		{
			name: "content_with_args",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<div>{{/* @content .Title */}}</div>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`@content directive takes no arguments`},
		},
		{
			name: "content_in_attr",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<div title="{{/* @content */}}"></div>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`@content marker is only allowed in HTML text context`},
		},
		{
			name: "content_in_textarea",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<textarea>{{/* @content */}}</textarea>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`@content marker is only allowed in HTML text context`},
		},
		{
			name: "content_in_script",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<script>{{/* @content */}}</script>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`@content marker is only allowed in HTML text context`},
		},
		{
			name: "typo_contnet_in_body",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<main>{{/* @contnet */}}</main>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}<p>x</p>`,
			},
			wantSubs: []string{`unknown directive "@contnet"`},
		},
		{
			name: "misplaced_layout_in_body",
			htmlFiles: map[string]string{
				"p.html": `{{/* @data *HomePage */}}<p>hi</p>{{/* @layout base .Base */}}`,
			},
			wantSubs: []string{`@layout directive must appear at the top of the template`},
		},
		{
			name: "layout_on_partial_without_data",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<div>{{/* @content */}}</div>{{end}}`,
				"part.html": `{{define "part"}}{{/* @layout base . */}}<p>x</p>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{template "part" .Base}}`,
			},
			wantSubs: []string{`@layout in a define block requires @data or @content`, `add @content for a layout`},
		},
		{
			name: "layout_self_cycle",
			htmlFiles: map[string]string{
				"base.html": "{{define \"base\"}}\n{{/* @layout base . */}}\n<div>{{/* @content */}}</div>{{end}}",
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`base.html:2:6:`, `cyclic @layout reference: base -> base`},
		},
		{
			name: "layout_two_node_cycle",
			htmlFiles: map[string]string{
				"a.html": "{{define \"sidebar\"}}\n{{/* @layout page . */}}\n<aside>{{/* @content */}}</aside>{{end}}",
				"b.html": "{{define \"page\"}}\n{{/* @layout sidebar . */}}\n<main>{{/* @content */}}</main>{{end}}",
				"p.html": `{{/* @data *HomePage */}}{{/* @layout sidebar .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`b.html:2:6:`, `cyclic @layout reference: sidebar -> page -> sidebar`},
		},
		{
			name: "layout_three_node_cycle",
			htmlFiles: map[string]string{
				"a.html": "{{define \"la\"}}\n{{/* @layout lb . */}}\n<div>{{/* @content */}}</div>{{end}}",
				"b.html": "{{define \"lb\"}}\n{{/* @layout lc . */}}\n<div>{{/* @content */}}</div>{{end}}",
				"c.html": "{{define \"lc\"}}\n{{/* @layout la . */}}\n<div>{{/* @content */}}</div>{{end}}",
				"p.html": `{{/* @data *HomePage */}}{{/* @layout la .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`c.html:2:6:`, `cyclic @layout reference: la -> lb -> lc -> la`},
		},
		{
			name: "layout_unreachable_cycle",
			htmlFiles: map[string]string{
				"a.html": "{{define \"lx\"}}\n{{/* @layout ly */}}\n<div>{{/* @content */}}</div>{{end}}",
				"b.html": "{{define \"ly\"}}\n{{/* @layout lx */}}\n<div>{{/* @content */}}</div>{{end}}",
				"p.html": `{{/* @data *HomePage */}}<p>ok</p>`,
			},
			wantSubs: []string{`cyclic @layout reference: lx -> ly -> lx`},
		},
		{
			name: "layout_cycle_without_pages",
			htmlFiles: map[string]string{
				"a.html": "{{define \"doc\"}}\n{{/* @layout pg */}}\n<div>{{/* @content */}}</div>{{end}}",
				"b.html": "{{define \"pg\"}}\n{{/* @layout doc */}}\n<div>{{/* @content */}}</div>{{end}}",
			},
			wantSubs: []string{`cyclic @layout reference: doc -> pg -> doc`},
		},
		{
			name: "error_in_nested_outer_layout_attaches_full_chain",
			htmlFiles: map[string]string{
				"outer.html": `{{define "outer"}}<p>{{.MissingField}}</p>{{/* @content */}}{{end}}`,
				"inner.html": "{{define \"inner\"}}\n{{/* @layout outer . */}}\n<section>{{/* @content */}}</section>{{end}}",
				"p.html":     "{{/* @data *HomePage */}}\n{{/* @layout inner .Base */}}\n<p>a</p>",
			},
			wantSubs: []string{`has no field or method MissingField`, `called from`, `inner.html:2`, `p.html:2`},
		},
		{
			name: "func_on_layout",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{/* @func RenderBase */}}<div>{{/* @content */}}</div>{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>x</p>`,
			},
			wantSubs: []string{`@func directive cannot be used on a layout template`},
		},
		{
			name: "cross_mode_html_to_text_layout",
			htmlFiles: map[string]string{
				"p.html": `{{/* @data *HomePage */}}{{/* @layout tbase .Base */}}<p>x</p>`,
			},
			textFiles: map[string]string{
				"tbase.txt": `{{define "tbase"}}[{{/* @content */}}]{{end}}`,
			},
			wantSubs: []string{`cannot use text layout "tbase" from html template`},
		},
		{
			name: "cross_mode_text_to_html_layout",
			htmlFiles: map[string]string{
				"hbase.html": `{{define "hbase"}}<div>{{/* @content */}}</div>{{end}}`,
			},
			textFiles: map[string]string{
				"p.txt": `{{/* @data *HomePage */}}{{/* @layout hbase .Base */}}hi`,
			},
			wantSubs: []string{`cannot use html layout "hbase" from text template`},
		},
		{
			name: "typo_in_mixed_leading_comment",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"p.html":    "{{/*\nSearch results\n@data *HomePage\n@layuot base .Base\n*/}}\n<p>ok</p>",
			},
			wantSubs: []string{`p.html:4:1:`, `unknown directive "@layuot"`},
		},
		{
			name: "layout_arg_typo_reports_exact_multiline_pos",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"p.html":    "{{/*\nPage header\n@data *HomePage\n@layout base .Base | unknownHelper\n*/}}\n<p>ok</p>",
			},
			wantSubs: []string{`p.html:4:22:`, `unknown function "unknownHelper"`, `@layout base .Base | unknownHelper`},
		},
		{
			name: "layout_arg_field_typo_reports_exact_col",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"p.html":    "{{/* @data *HomePage */}}\n{{/* @layout base .NoSuchField */}}\n<p>ok</p>",
			},
			wantSubs: []string{`p.html:2:19:`, `has no field or method NoSuchField`},
		},
		{
			name: "layout_generated_name_collision_hint",
			htmlFiles: map[string]string{
				"a.html": `{{define "base_one"}}<div>{{/* @content */}}</div>{{end}}`,
				"b.html": `{{define "base-one"}}<p>x</p>{{end}}`,
				"p.html": `{{/* @data *HomePage */}}{{/* @layout base_one */}}{{template "base-one"}}`,
			},
			wantSubs: []string{`generated function name "renderBaseOne" conflicts`, `update its @layout references`},
		},
		{
			name: "layout_arg_decl_rejected",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"p.html":    `{{/* @data *HomePage */}}{{/* @layout base $x := .Base */}}<p>ok</p>`,
			},
			wantSubs: []string{`invalid @layout argument`},
		},
		{
			name: "layout_type_mismatch_inferred",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"a.html":    `{{/* @data *HomePage */}}{{/* @layout base .Base */}}<p>a</p>`,
				"b.html":    `{{/* @data *OtherData */}}{{/* @layout base . */}}<p>b</p>`,
			},
			wantSubs: []string{`layout "base" expects *BaseData, got *OtherData`},
		},
		{
			name: "layout_unused_data_hint",
			htmlFiles: map[string]string{
				"bare.html": `{{define "bare"}}<main>{{/* @content */}}</main>{{end}}`,
				"a.html":    `{{/* @data *HomePage */}}{{/* @layout bare . */}}<p>a</p>`,
				"b.html":    `{{/* @data *OtherData */}}{{/* @layout bare . */}}<p>b</p>`,
			},
			wantSubs: []string{
				`layout "bare" expects *HomePage, got *OtherData`,
				`layout "bare" does not use its data; use {{/* @layout bare */}} without an argument at all call sites`,
			},
		},
		{
			name: "layout_explicit_data_mismatch",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{/* @data *BaseData */}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"b.html":    `{{/* @data *OtherData */}}{{/* @layout base . */}}<p>b</p>`,
			},
			wantSubs: []string{`layout "base" expects *BaseData, got *OtherData`, `layout "base" declares @data *BaseData`},
		},
		{
			name: "layout_unexpected_arg_for_no_data",
			htmlFiles: map[string]string{
				"bare.html": `{{define "bare"}}{{/* @data none */}}<div>{{/* @content */}}</div>{{end}}`,
				"a.html":    `{{/* @data *HomePage */}}{{/* @layout bare .Base */}}<p>a</p>`,
			},
			wantSubs: []string{`layout "bare" expects no data argument`, `use {{/* @layout bare */}} without an argument`},
		},
		{
			name: "layout_missing_required_arg",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}{{/* @data *BaseData */}}<p>{{.Title}}</p>{{/* @content */}}{{end}}`,
				"a.html":    `{{/* @data *HomePage */}}{{/* @layout base */}}<p>a</p>`,
			},
			wantSubs: []string{`layout "base" requires data of type *BaseData`},
		},
		{
			name: "error_inside_layout_attaches_caller",
			htmlFiles: map[string]string{
				"base.html": `{{define "base"}}<p>{{.MissingField}}</p>{{/* @content */}}{{end}}`,
				"a.html":    "{{/* @data *HomePage */}}\n{{/* @layout base .Base */}}\n<p>a</p>",
			},
			wantSubs: []string{`has no field or method MissingField`, `called from`, `a.html:2`},
		},
	}

	for _, tc := range negCases {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			subDir := filepath.Join(viewsDir, "neg_"+tc.name)
			var htmlPaths, textPaths []string
			for name, content := range tc.htmlFiles {
				p := filepath.Join(subDir, name)
				writeFile(t, p, content)
				htmlPaths = append(htmlPaths, p)
			}
			for name, content := range tc.textFiles {
				p := filepath.Join(subDir, name)
				writeFile(t, p, content)
				textPaths = append(textPaths, p)
			}
			_, err := compiler.Compile(compiler.Config{
				WorkDir:   viewsDir,
				Templates: htmlPaths,
				Text:      textPaths,
				Recv:      "t *Templates",
				Out:       "templates_gen.go",
			})
			if err == nil {
				t.Fatalf("expected error containing %v, got nil", tc.wantSubs)
			}
			msg := err.Error()
			for _, sub := range tc.wantSubs {
				if !strings.Contains(msg, sub) {
					t.Fatalf("error = %q, want substring %q", msg, sub)
				}
			}
		})
	}

	// Verify layout collision against package-level func and receiver method
	// does NOT suggest @func (which layouts forbid).
	t.Run("layout_pkg_and_recv_collision_hints", func(t *testing.T) {
		clashDir := setupTempModule(t, "example.test/layout_clash", map[string]string{
			"views/types.go": `package views

type Views struct{}
func (v *Views) renderBase() {}
func renderShell() {}
type Page struct{}
`,
			"views/pkg/base.html":  `{{define "shell"}}<div>{{/* @content */}}</div>{{end}}`,
			"views/pkg/p.html":     `{{/* @data *Page */}}{{/* @layout shell */}}<p>x</p>`,
			"views/recv/base.html": `{{define "base"}}<div>{{/* @content */}}</div>{{end}}`,
			"views/recv/p.html":    `{{/* @data *Page */}}{{/* @layout base */}}<p>x</p>`,
		})
		clashViews := filepath.Join(clashDir, "views")

		_, err := compiler.Compile(compiler.Config{
			WorkDir:   clashViews,
			Templates: []string{"pkg"},
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected package collision error, got nil")
		}
		if strings.Contains(err.Error(), "@func") || !strings.Contains(err.Error(), "update @layout references") {
			t.Fatalf("unexpected pkg collision error:\n%s", err.Error())
		}

		_, err = compiler.Compile(compiler.Config{
			WorkDir:   clashViews,
			Templates: []string{"recv"},
			Recv:      "v *Views",
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected receiver method collision error, got nil")
		}
		if strings.Contains(err.Error(), "@func") || !strings.Contains(err.Error(), "update @layout references") {
			t.Fatalf("unexpected recv collision error:\n%s", err.Error())
		}
	})

	// Nested layouts: 2- and 3-level nesting, file-root nested layout, conditional
	// skipping of inner layout + page body, recursive partial coexistence, -text
	// nested layouts, zero allocs with in-loop model, and type-conflict hint checks.
	t.Run("nested_layouts_e2e", func(t *testing.T) {
		nestedDir := setupTempModule(t, "example.test/nested_layouts", map[string]string{
			"views/types.go": `package views

type Views struct {
	InnerCalls int
	PageCalls  int
}

func (v *Views) trackInner() string {
	v.InnerCalls++
	return "side"
}

func (v *Views) trackPage() string {
	v.PageCalls++
	return "body"
}

type DocData struct {
	Lang  string
	Title string
	Show  bool
}

type PageShell struct {
	Doc   DocData
	Brand string
}

type SidebarPage struct {
	Shell PageShell
	Items []string
}

type Node struct {
	Name  string
	Child *Node
}

type TreePage struct {
	Shell PageShell
	Root  *Node
}

type MailWrap struct {
	Subject string
	Tag     string
}

type MailNote struct {
	Wrap MailWrap
	Body string
}

type AltShell struct {
	Code int
}
`,
			"views/templates/document.html": `{{define "document" -}}
{{if .Show}}<!doctype html><html lang="{{.Lang}}"><head><title>{{.Title}}</title></head><body>{{/* @content */}}</body></html>{{else}}offline{{end}}
{{- end}}`,
			"views/templates/page.html": `{{define "page" -}}
{{/* @layout document .Doc */ -}}
<div class="page" data-brand="{{.Brand}}">{{/* @content */}}</div>
{{- end}}`,
			"views/templates/sidebar.html": `{{define "sidebar" -}}
{{/* @layout page . */ -}}
<aside>{{trackInner}}</aside><main>{{/* @content */}}</main>
{{- end}}`,
			"views/templates/filewrap.html": `{{/* @layout document .Doc */ -}}
<article>{{/* @content */}}</article>`,
			"views/templates/home.html": `{{/* @data *SidebarPage */ -}}
{{/* @layout sidebar .Shell */ -}}
<h1>{{trackPage}}</h1><ul>{{range .Items}}<li>{{.}}</li>{{end}}</ul>`,
			"views/templates/tree.html": `{{/* @data *TreePage */ -}}
{{/* @layout filewrap.html .Shell */ -}}
{{template "tree-node" .Root -}}
{{define "tree-node" -}}
<span>{{.Name}}{{with .Child}}{{template "tree-node" .}}{{end}}</span>
{{- end}}`,
			"views/mail/layouts.txt": `{{define "mail-outer" -}}
Subject: {{.Subject}}
{{/* @content */}}
--
{{- end}}
{{define "mail-inner" -}}
{{/* @layout mail-outer . */ -}}
[{{.Tag}}] {{/* @content */}}
{{- end}}`,
			"views/mail/note.txt": `{{/* @data *MailNote */ -}}
{{/* @layout mail-inner .Wrap */ -}}
{{.Body}}`,
		})

		nViews := filepath.Join(nestedDir, "views")
		if _, err := compiler.Run(compiler.Config{
			WorkDir:   nViews,
			Templates: []string{"templates"},
			Text:      []string{"mail"},
			Recv:      "v *Views",
			Out:       "templates_gen.go",
		}); err != nil {
			t.Fatalf("compiler.Run nested layouts: %v", err)
		}

		writeFile(t, filepath.Join(nViews, "nested_test.go"), `package views

import (
	"testing"

	"github.com/levmv/tpl"
)

func TestNestedLayoutsRenderAndZeroAllocs(t *testing.T) {
	v := &Views{}
	p := SidebarPage{
		Shell: PageShell{
			Doc:   DocData{Lang: "en", Title: "Home", Show: true},
			Brand: "Acme",
		},
		Items: []string{"x", "y"},
	}
	want := "<!doctype html><html lang=\"en\"><head><title>Home</title></head><body><div class=\"page\" data-brand=\"Acme\"><aside>side</aside><main><h1>body</h1><ul><li>x</li><li>y</li></ul></main></div></body></html>"
	if got := tpl.RenderString(v.Home, &p); got != want {
		t.Fatalf("Home:\ngot:  %q\nwant: %q", got, want)
	}
	if v.InnerCalls != 1 || v.PageCalls != 1 {
		t.Fatalf("calls = (%d, %d), want (1, 1)", v.InnerCalls, v.PageCalls)
	}

	// Skipping @content branch in outer layout skips both inner layout and page body.
	v.InnerCalls, v.PageCalls = 0, 0
	pOff := p
	pOff.Shell.Doc.Show = false
	if got := tpl.RenderString(v.Home, &pOff); got != "offline" {
		t.Fatalf("Home offline = %q, want \"offline\"", got)
	}
	if v.InnerCalls != 0 || v.PageCalls != 0 {
		t.Fatalf("skipped branch calls = (%d, %d), want (0, 0)", v.InnerCalls, v.PageCalls)
	}

	// File-root nested layout + recursive partial still works cleanly.
	tp := TreePage{
		Shell: PageShell{Doc: DocData{Lang: "en", Title: "Tree", Show: true}},
		Root:  &Node{Name: "a", Child: &Node{Name: "b"}},
	}
	wantTree := "<!doctype html><html lang=\"en\"><head><title>Tree</title></head><body><article><span>a<span>b</span></span></article></body></html>"
	if got := tpl.RenderString(v.Tree, &tp); got != wantTree {
		t.Fatalf("Tree:\ngot:  %q\nwant: %q", got, wantTree)
	}

	// Nested plain-text layouts.
	mn := MailNote{Wrap: MailWrap{Subject: "Hi & All", Tag: "INFO"}, Body: "Hello"}
	if got := tpl.RenderString(v.Note, &mn); got != "Subject: Hi & All\n[INFO] Hello\n--" {
		t.Fatalf("Note = %q", got)
	}

	// Zero allocs for 3-level nested layout with page struct built inside loop.
	tw := tpl.Acquire()
	defer tw.Release()
	items := []string{"x", "y"}
	v.Home(tw, &p)
	allocs := testing.AllocsPerRun(200, func() {
		tw.Reset()
		page := SidebarPage{
			Shell: PageShell{
				Doc:   DocData{Lang: "en", Title: "Home", Show: true},
				Brand: "Acme",
			},
			Items: items,
		}
		v.Home(tw, &page)
	})
	if allocs != 0 {
		t.Fatalf("3-level nested layout (in-loop model) = %.1f allocs/run, want 0", allocs)
	}
}
`)
		runGoTest(t, nestedDir)

		// Verify type-conflict hint on nested layout whose body has no '.' or '$',
		// only its @layout directive passes '.'. Must NOT suggest dropping arg.
		t.Run("nested_layout_forwarding_dot_keeps_common_field_hint", func(t *testing.T) {
			sub := filepath.Join(nViews, "fwd_hint")
			writeFile(t, filepath.Join(sub, "layouts.html"),
				`{{define "page"}}<p>{{.Brand}}</p>{{/* @content */}}{{end}}`+
					`{{define "sidebar"}}{{/* @layout page . */}}<aside>{{/* @content */}}</aside>{{end}}`)
			writeFile(t, filepath.Join(sub, "a.html"), `{{/* @data *SidebarPage */}}{{/* @layout sidebar .Shell */}}<p>a</p>`)
			writeFile(t, filepath.Join(sub, "b.html"), `{{/* @data *AltShell */}}{{/* @layout sidebar . */}}<p>b</p>`)
			_, err := compiler.Compile(compiler.Config{
				WorkDir:   nViews,
				Templates: []string{sub},
				Recv:      "v *Views",
				Out:       "templates_gen.go",
			})
			if err == nil {
				t.Fatal("expected type mismatch error, got nil")
			}
			msg := err.Error()
			if strings.Contains(msg, "does not use its data") || strings.Contains(msg, "without an argument") {
				t.Fatalf("forwarding layout should NOT suggest dropping data:\n%s", msg)
			}
			if !strings.Contains(msg, "pass a common field") {
				t.Fatalf("expected common-field hint, got:\n%s", msg)
			}
		})

		// Verify nested layout that truly uses no data (neither in body nor in @layout)
		// DOES suggest dropping the argument.
		t.Run("nested_layout_truly_unused_data_suggests_no_arg", func(t *testing.T) {
			sub := filepath.Join(nViews, "unused_nested_hint")
			writeFile(t, filepath.Join(sub, "layouts.html"),
				`{{define "outer"}}<div>{{/* @content */}}</div>{{end}}`+
					`{{define "inner"}}{{/* @layout outer */}}<section>{{/* @content */}}</section>{{end}}`)
			writeFile(t, filepath.Join(sub, "a.html"), `{{/* @data *SidebarPage */}}{{/* @layout inner .Shell */}}<p>a</p>`)
			writeFile(t, filepath.Join(sub, "b.html"), `{{/* @data *AltShell */}}{{/* @layout inner . */}}<p>b</p>`)
			_, err := compiler.Compile(compiler.Config{
				WorkDir:   nViews,
				Templates: []string{sub},
				Recv:      "v *Views",
				Out:       "templates_gen.go",
			})
			if err == nil {
				t.Fatal("expected type mismatch error, got nil")
			}
			msg := err.Error()
			want := `layout "inner" does not use its data; use {{/* @layout inner */}} without an argument at all call sites`
			if !strings.Contains(msg, want) {
				t.Fatalf("error = %q, want substring %q", msg, want)
			}
		})
	})
}

func TestCompilerDiagnosticHints(t *testing.T) {
	dir := setupTempModule(t, "example.test/hints", map[string]string{
		"views/types.go": `package views

type Group struct {
	Name string
}

type PageA struct {
	Title  string
	Meta   Group
	Groups []Group
}

type PageB struct {
	Label string
}

func siteVer() string { return "1" }
`,
	})
	viewsDir := filepath.Join(dir, "views")

	t.Run("struct_in_with_suggests_var_binding", func(t *testing.T) {
		p := filepath.Join(viewsDir, "with_index.html")
		writeFile(t, p, `{{/* @data *PageA */}}{{with index .Groups 0}}{{.Name}}{{end}}`)
		_, err := compiler.Compile(compiler.Config{
			WorkDir:   viewsDir,
			Templates: []string{p},
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		msg := err.Error()
		for _, want := range []string{
			"struct value of type Group cannot be used as a condition",
			"to bind a value, use {{$x := index .Groups 0}} and refer to its fields as {{$x.Field}}",
		} {
			if !strings.Contains(msg, want) {
				t.Fatalf("error = %q, want substring %q", msg, want)
			}
		}
	})

	t.Run("struct_in_with_decl_preserves_var_name", func(t *testing.T) {
		p := filepath.Join(viewsDir, "with_decl.html")
		writeFile(t, p, `{{/* @data *PageA */}}{{with $g := index .Groups 0}}{{$g.Name}}{{end}}`)
		_, err := compiler.Compile(compiler.Config{
			WorkDir:   viewsDir,
			Templates: []string{p},
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		msg := err.Error()
		want := "to bind a value, use {{$g := index .Groups 0}} and refer to its fields as {{$g.Field}}"
		if !strings.Contains(msg, want) {
			t.Fatalf("error = %q, want substring %q", msg, want)
		}
	})

	t.Run("struct_in_if_keeps_condition_hint", func(t *testing.T) {
		p := filepath.Join(viewsDir, "if_struct.html")
		writeFile(t, p, `{{/* @data *PageA */}}{{if .Meta}}{{.Meta.Name}}{{end}}`)
		_, err := compiler.Compile(compiler.Config{
			WorkDir:   viewsDir,
			Templates: []string{p},
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		msg := err.Error()
		if !strings.Contains(msg, "check a specific field (e.g. .Field.URL) or use a pointer") {
			t.Fatalf("error = %q, want original if hint", msg)
		}
		if strings.Contains(msg, "to bind a value") {
			t.Fatalf("if should not receive with hint: %q", msg)
		}
	})

	t.Run("static_partial_called_with_mismatched_types", func(t *testing.T) {
		sub := filepath.Join(viewsDir, "static_partial")
		writeFile(t, filepath.Join(sub, "metrika.html"), `{{define "metrika"}}<script src="/m.js"></script>{{/* static */}}{{end}}`)
		writeFile(t, filepath.Join(sub, "a.html"), `{{/* @data *PageA */}}{{template "metrika" .}}`)
		writeFile(t, filepath.Join(sub, "b.html"), `{{/* @data *PageB */}}{{template "metrika" .}}`)
		_, err := compiler.Compile(compiler.Config{
			WorkDir:   viewsDir,
			Templates: []string{sub},
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		msg := err.Error()
		for _, want := range []string{
			`template "metrika" expects *PageA, got *PageB`,
			`template "metrika" does not use its data; call {{template "metrika"}} without an argument at all call sites`,
		} {
			if !strings.Contains(msg, want) {
				t.Fatalf("error = %q, want substring %q", msg, want)
			}
		}
	})

	t.Run("partial_using_root_inside_with_keeps_common_field_hint", func(t *testing.T) {
		sub := filepath.Join(viewsDir, "uses_root_partial")
		writeFile(t, filepath.Join(sub, "part.html"), `{{define "banner"}}{{with siteVer}}<span>{{$.Title}}</span>{{end}}{{end}}`)
		writeFile(t, filepath.Join(sub, "a.html"), `{{/* @data *PageA */}}{{template "banner" .}}`)
		writeFile(t, filepath.Join(sub, "b.html"), `{{/* @data *PageB */}}{{template "banner" .}}`)
		_, err := compiler.Compile(compiler.Config{
			WorkDir:   viewsDir,
			Templates: []string{sub},
			Out:       "templates_gen.go",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		msg := err.Error()
		if strings.Contains(msg, "does not use its data") {
			t.Fatalf("partial using $.Title inside with should NOT be flagged as unused-data: %q", msg)
		}
		if !strings.Contains(msg, "pass a common field") {
			t.Fatalf("error = %q, want common-field hint", msg)
		}
	})
}
