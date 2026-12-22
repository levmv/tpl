package tpl_test

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/levmv/tpl"
)

// --- Example A: news aggregator style (free functions, tpl.Scratch, streaming) ---

type rawArticleBytes []byte
type rawExcerptBytes []byte

type navMenuItem struct {
	Name string
	URL  string
}

type newsHead struct {
	Title       string
	Description string
	TopMenu     []navMenuItem
	CurPath     string
}

type NewsSummary struct {
	ID       int
	SourceID int
	Date     int64
	Title    string
	Short    rawExcerptBytes
}

type newsDetail struct {
	NewsSummary
	Text rawArticleBytes
}

type newsItemPage struct {
	Head     newsHead
	Item     *newsDetail
	LastNews []NewsSummary
}

type archivePage struct {
	Head  newsHead
	Name  string
	Items []NewsSummary
}

func trustedArticleHTML(b rawArticleBytes) tpl.HTMLBytes { return tpl.HTMLBytes(b) }
func trustedExcerptHTML(b rawExcerptBytes) tpl.HTMLBytes { return tpl.HTMLBytes(b) }

func sourceTitle(item NewsSummary) string {
	switch item.SourceID {
	case 1:
		return "Daily Herald"
	case 2:
		return "City Chronicle"
	default:
		return "Regional Desk"
	}
}

func formatTimestamp(dst tpl.Scratch, ts int64) []byte {
	sec := ts % 86400
	day := int((ts/86400)%28) + 1
	hour := int(sec / 3600)
	minute := int((sec % 3600) / 60)

	dst = strconv.AppendInt(dst, int64(day), 10)
	dst = append(dst, " Dec 2026, "...)
	dst = strconv.AppendInt(dst, int64(hour), 10)
	dst = append(dst, ':')
	if minute < 10 {
		dst = append(dst, '0')
	}
	dst = strconv.AppendInt(dst, int64(minute), 10)
	return dst
}

func formatTimestampString(ts int64) string {
	var buf [48]byte
	return string(formatTimestamp(buf[:0], ts))
}

func buildNewsURL(dst tpl.Scratch, item NewsSummary) []byte {
	dst = append(dst, "/item/"...)
	return strconv.AppendInt(dst, int64(item.ID), 10)
}

func buildNewsURLString(item NewsSummary) string {
	var buf [32]byte
	return string(buildNewsURL(buf[:0], item))
}

func renderNewsHead(tw *tpl.Writer, p *newsHead) {
	tw.Raw("<!DOCTYPE html>\n<html lang=\"en\">\n<head><title>")
	tw.HTML(p.Title)
	tw.Raw("</title>")
	if p.Description != "" {
		tw.Raw("<meta name=\"description\" content=\"")
		tw.Attr(p.Description)
		tw.Raw("\">")
	}
	tw.Raw("</head>\n<body>\n<nav>")
	for i := range p.TopMenu {
		m := &p.TopMenu[i]
		if p.CurPath == m.URL {
			tw.Raw("<span class=\"active\">")
			tw.HTML(m.Name)
			tw.Raw("</span>")
		} else {
			tw.Raw("<a href=\"")
			tw.URLAttr(m.URL)
			tw.Raw("\">")
			tw.HTML(m.Name)
			tw.Raw("</a>")
		}
	}
	tw.Raw("</nav>\n")
}

func renderNewsFoot(tw *tpl.Writer) {
	tw.Raw("\n<footer><a href=\"/about\">About</a></footer>\n</body>\n</html>")
}

func renderNewsItem(tw *tpl.Writer, p *newsItemPage) {
	renderNewsHead(tw, &p.Head)
	tw.Raw("<div class=\"page\">\n  <div class=\"page__top\">")
	if p.Item.SourceID != 42 {
		tw.Raw("<div>")
		tw.HTML(formatTimestamp(tw.Scratch(), p.Item.Date))
		tw.Raw("</div>")
	}
	tw.Raw("\n    <a href=\"/source/")
	tw.Int(p.Item.SourceID)
	tw.Raw("\">")
	tw.HTML(sourceTitle(p.Item.NewsSummary))
	tw.Raw("</a>\n  </div>\n  <article class=\"s__")
	tw.Int(p.Item.SourceID)
	tw.Raw("\">\n    <h1>")
	tw.HTML(p.Item.Title)
	tw.Raw("</h1>\n    ")
	tw.Raw(trustedArticleHTML(p.Item.Text))
	tw.Raw("\n  </article>")
	for i := range p.LastNews {
		v := &p.LastNews[i]
		tw.Raw("\n    <div class=\"feed__item\">\n      <div class=\"feed__item_date\">")
		tw.HTML(formatTimestamp(tw.Scratch(), v.Date))
		tw.Raw("</div>\n      <a href=\"")
		tw.URLAttr(buildNewsURL(tw.Scratch(), *v))
		tw.Raw("\">")
		tw.HTML(v.Title)
		tw.Raw("</a>\n      <div class=\"feed__item_short\">")
		tw.Raw(trustedExcerptHTML(v.Short))
		tw.Raw("</div>\n    </div>")
	}
	tw.Raw("\n</div>")
	renderNewsFoot(tw)
}

func renderArchiveScratch(tw *tpl.Writer, p *archivePage) {
	renderNewsHead(tw, &p.Head)
	tw.Raw("<div class=\"archive\"><h1>")
	tw.HTML(p.Name)
	tw.Raw("</h1><div class=\"feed\">")
	for i := range p.Items {
		v := &p.Items[i]
		tw.Raw("<div class=\"feed__item\"><div class=\"feed__item_date\">")
		tw.HTML(formatTimestamp(tw.Scratch(), v.Date))
		tw.Raw("</div><a href=\"")
		tw.URLAttr(buildNewsURL(tw.Scratch(), *v))
		tw.Raw("\">")
		tw.HTML(v.Title)
		tw.Raw("</a><div class=\"feed__item_short\">")
		tw.Raw(trustedExcerptHTML(v.Short))
		tw.Raw("</div></div>")
	}
	tw.Raw("</div></div>")
	renderNewsFoot(tw)
}

func renderArchiveStrings(tw *tpl.Writer, p *archivePage) {
	renderNewsHead(tw, &p.Head)
	tw.Raw("<div class=\"archive\"><h1>")
	tw.HTML(p.Name)
	tw.Raw("</h1><div class=\"feed\">")
	for i := range p.Items {
		v := &p.Items[i]
		tw.Raw("<div class=\"feed__item\"><div class=\"feed__item_date\">")
		tw.HTML(formatTimestampString(v.Date))
		tw.Raw("</div><a href=\"")
		tw.URLAttr(buildNewsURLString(*v))
		tw.Raw("\">")
		tw.HTML(v.Title)
		tw.Raw("</a><div class=\"feed__item_short\">")
		tw.Raw(trustedExcerptHTML(v.Short))
		tw.Raw("</div></div>")
	}
	tw.Raw("</div></div>")
	renderNewsFoot(tw)
}

// --- Example B: editorial portal style (receiver methods, fragments, srcset, JSON) ---

type portalTemplates struct {
	asset func(string) string
}

type portalPageView struct {
	Title   string
	AdCodes tpl.JSON
}

type portalArticle struct {
	ID   int64
	Name string
}

type portalSinglePhoto struct {
	URL       string
	RetinaURL string
	MaxWidth  int64
}

type feedCard struct {
	URL      string
	Name     string
	NewsDate string
	Short    tpl.HTML
	PhotoURL string
	Retina   string
}

type portalArticleView struct {
	Page        portalPageView
	Item        portalArticle
	Short       tpl.HTML
	Text        tpl.HTML
	SinglePhoto *portalSinglePhoto
	Related     []feedCard
}

func (t *portalTemplates) renderHead(tw *tpl.Writer, p *portalPageView) {
	tw.Raw("<!DOCTYPE html>\n<html lang=\"en\">\n<head><title>")
	tw.HTML(p.Title)
	tw.Raw("</title><link rel=\"stylesheet\" href=\"")
	tw.URLAttr(t.asset("public.css"))
	tw.Raw("\"></head>\n<body>")
}

func (t *portalTemplates) renderFoot(tw *tpl.Writer, p *portalPageView) {
	tw.Raw("<script type=\"application/json\" id=\"page_ads\">")
	tw.JSON(p.AdCodes)
	tw.Raw("</script><script src=\"")
	tw.URLAttr(t.asset("public.js"))
	tw.Raw("\" defer></script>\n</body>\n</html>")
}

func (t *portalTemplates) Article(tw *tpl.Writer, p *portalArticleView) {
	t.renderHead(tw, &p.Page)
	tw.Raw("\n<main class=\"layout__main\">\n    <div class=\"item__articles\" data-id=\"")
	tw.Int(p.Item.ID)
	tw.Raw("\">")
	t.ArticleBody(tw, p)
	tw.Raw("</div>\n    <div class=\"item_also\">")
	for i := range p.Related {
		t.FeedCard(tw, &p.Related[i])
	}
	tw.Raw("</div>\n</main>\n")
	t.renderFoot(tw, &p.Page)
}

func (t *portalTemplates) ArticleBody(tw *tpl.Writer, p *portalArticleView) {
	tw.Raw("<article class=\"item__article\">\n    <h1>")
	tw.HTML(p.Item.Name)
	tw.Raw("</h1>")
	if v := p.SinglePhoto; v != nil {
		tw.Raw("\n    <div class=\"item_photo__block\" style=\"max-width: ")
		tw.Int(v.MaxWidth)
		tw.Raw("px\">\n        <img src=\"")
		tw.URLAttr(v.URL)
		tw.Raw("\"")
		if s := v.RetinaURL; s != "" {
			tw.Raw(" srcset=\"")
			tw.SrcSetURL(s)
			tw.Raw(" 2x\"")
		}
		tw.Raw(">\n    </div>")
	}
	tw.Raw("\n    <div class=\"item__short\">")
	tw.Raw(p.Short)
	tw.Raw("</div>\n    ")
	tw.Raw(p.Text)
	tw.Raw("\n</article>")
}

func (t *portalTemplates) FeedCard(tw *tpl.Writer, p *feedCard) {
	tw.Raw("<div class=\"feed_card\">")
	if p.PhotoURL != "" {
		tw.Raw("<a href=\"")
		tw.URLAttr(p.URL)
		tw.Raw("\"><img src=\"")
		tw.URLAttr(p.PhotoURL)
		tw.Raw("\"")
		if p.Retina != "" {
			tw.Raw(" srcset=\"")
			tw.SrcSetURL(p.Retina)
			tw.Raw(" 2x\"")
		}
		tw.Raw(" alt=\"\"></a>")
	}
	tw.Raw("<span class=\"feed_card__date\">")
	tw.HTML(p.NewsDate)
	tw.Raw("</span><a href=\"")
	tw.URLAttr(p.URL)
	tw.Raw("\" class=\"feed_card__title\">")
	tw.HTML(p.Name)
	tw.Raw("</a><div class=\"feed_card__short\">")
	tw.Raw(p.Short)
	tw.Raw("</div></div>")
}

// --- Fixture builders ---

func makeNewsItemPage() *newsItemPage {
	last := make([]NewsSummary, 5)
	for i := range last {
		last[i] = NewsSummary{
			ID:       900000 + i,
			SourceID: (i % 2) + 1,
			Date:     1797900000 + int64(i*600),
			Title:    fmt.Sprintf("Headline #%d with & quotes \"test\"", i+1),
			Short:    rawExcerptBytes("<p>Short excerpt with <b>emphasis</b>.</p>"),
		}
	}
	return &newsItemPage{
		Head: newsHead{
			Title:       "Top Story & <Event>",
			Description: "Summary of \"top\" story",
			TopMenu: []navMenuItem{
				{Name: "Home", URL: "/"},
				{Name: "Feed", URL: "/feed"},
				{Name: "Search", URL: "/search"},
			},
			CurPath: "/feed",
		},
		Item: &newsDetail{
			NewsSummary: NewsSummary{
				ID:       901234,
				SourceID: 1,
				Date:     1797942000,
				Title:    "City park & square renovation update",
				Short:    rawExcerptBytes("<p>Brief article lead.</p>"),
			},
			Text: rawArticleBytes(strings.Repeat("<p>Sanitized article body paragraph describing recent local developments.</p>\n", 12)),
		},
		LastNews: last,
	}
}

func makeArchivePage(n int) *archivePage {
	items := make([]NewsSummary, n)
	for i := range items {
		items[i] = NewsSummary{
			ID:       800000 + i,
			SourceID: 1,
			Date:     1797900000 + int64(i*300),
			Title:    fmt.Sprintf("Archive item #%d: overview of city infrastructure and public transport updates", i+1),
			Short:    rawExcerptBytes("<p>Detailed archive excerpt covering municipal infrastructure, transport schedules, and public works announced this month across the region.</p>"),
		}
	}
	return &archivePage{
		Head: newsHead{
			Title: "Daily Herald — Archive",
			TopMenu: []navMenuItem{
				{Name: "Home", URL: "/"},
				{Name: "Feed", URL: "/feed"},
			},
			CurPath: "/",
		},
		Name:  "Daily Herald",
		Items: items,
	}
}

func makeFeedCards(n int) []feedCard {
	items := make([]feedCard, n)
	for i := range items {
		items[i] = feedCard{
			URL:      fmt.Sprintf("/news/2026/12/22/article-%d", i+1),
			Name:     fmt.Sprintf("Editorial story #%d — details & takeaways", i+1),
			NewsDate: "22 Dec, 12:30",
			Short:    tpl.HTML("Short editorial lead with &laquo;quotes&raquo;."),
			PhotoURL: fmt.Sprintf("/p/r400x260,q75/photo-%d.jpg", i+1),
			Retina:   fmt.Sprintf("/p/r800x520,q75/photo-%d.jpg", i+1),
		}
	}
	return items
}

func makePortalArticleView(photo *portalSinglePhoto) *portalArticleView {
	adJSON, err := tpl.MarshalJSON([]map[string]string{
		{"slot": "ad_side_1", "html": "<div>banner &amp; promo</div>"},
	})
	if err != nil {
		panic(err)
	}
	return &portalArticleView{
		Page: portalPageView{
			Title:   "Feature Article — Portal",
			AdCodes: adJSON,
		},
		Item: portalArticle{
			ID:   74828,
			Name: "Year in review: key figures & highlights",
		},
		Short:       tpl.HTML("<p>Article lead with &laquo;quotes&raquo;.</p>"),
		Text:        tpl.HTML(strings.Repeat("<p>Main editorial body paragraph.</p>\n", 8)),
		SinglePhoto: photo,
		Related:     makeFeedCards(4),
	}
}

// --- Parity tests against stdlib html/template ---

func TestGoldenNewsItemParity(t *testing.T) {
	const stdTplSrc = `{{- define "head" -}}
<!DOCTYPE html>
<html lang="en">
<head><title>{{.Title}}</title>{{if .Description}}<meta name="description" content="{{.Description}}">{{end}}</head>
<body>
<nav>{{range .TopMenu}}{{if eq $.CurPath .URL}}<span class="active">{{.Name}}</span>{{else}}<a href="{{.URL}}">{{.Name}}</a>{{end}}{{end}}</nav>
{{end -}}
{{- define "foot" }}
<footer><a href="/about">About</a></footer>
</body>
</html>{{end -}}
{{- template "head" .Head -}}
<div class="page">
  <div class="page__top">
    {{- if ne .Item.SourceID 42}}<div>{{formatDate .Item.Date}}</div>{{end}}
    <a href="/source/{{.Item.SourceID}}">{{sourceName .Item.NewsSummary}}</a>
  </div>
  <article class="s__{{.Item.SourceID}}">
    <h1>{{.Item.Title}}</h1>
    {{articleHTML .Item.Text}}
  </article>
  {{- range .LastNews}}
    <div class="feed__item">
      <div class="feed__item_date">{{formatDate .Date}}</div>
      <a href="{{itemURL .}}">{{.Title}}</a>
      <div class="feed__item_short">{{shortHTML .Short}}</div>
    </div>
  {{- end}}
</div>
{{- template "foot" -}}`

	stdTpl := template.Must(template.New("item").Funcs(template.FuncMap{
		"formatDate":  formatTimestampString,
		"sourceName":  sourceTitle,
		"itemURL":     buildNewsURLString,
		"articleHTML": func(b rawArticleBytes) template.HTML { return template.HTML(b) },
		"shortHTML":   func(b rawExcerptBytes) template.HTML { return template.HTML(b) },
	}).Parse(stdTplSrc))

	for _, sourceID := range []int{1, 42} {
		page := makeNewsItemPage()
		page.Item.SourceID = sourceID

		var want bytes.Buffer
		if err := stdTpl.Execute(&want, page); err != nil {
			t.Fatalf("stdlib Execute: %v", err)
		}

		mem := tpl.Acquire()
		renderNewsItem(mem, page)
		gotMem := mem.String()
		mem.Release()

		var stream bytes.Buffer
		if err := tpl.WriteStream(&stream, renderNewsItem, page); err != nil {
			t.Fatalf("WriteStream: %v", err)
		}

		if gotMem != want.String() {
			t.Fatalf("sourceID=%d in-memory mismatch:\ngot:\n%s\nwant:\n%s", sourceID, gotMem, want.String())
		}
		if stream.String() != want.String() {
			t.Fatalf("sourceID=%d stream mismatch:\ngot:\n%s\nwant:\n%s", sourceID, stream.String(), want.String())
		}
	}
}

func TestGoldenPortalArticleParity(t *testing.T) {
	const stdTplSrc = `{{define "head" -}}
<!DOCTYPE html>
<html lang="en">
<head><title>{{.Title}}</title><link rel="stylesheet" href="{{asset "public.css"}}"></head>
<body>
{{- end}}
{{define "foot" -}}
<script type="application/json" id="page_ads">{{.AdCodes}}</script><script src="{{asset "public.js"}}" defer></script>
</body>
</html>
{{- end}}
{{define "article" -}}
{{template "head" .Page}}
<main class="layout__main">
    <div class="item__articles" data-id="{{.Item.ID}}">
        {{- template "article_body" . -}}
    </div>
    <div class="item_also">
        {{- range .Related}}{{template "feed_card" .}}{{end -}}
    </div>
</main>
{{template "foot" .Page}}
{{- end}}
{{define "article_body" -}}
<article class="item__article">
    <h1>{{.Item.Name}}</h1>
    {{- with .SinglePhoto}}
    <div class="item_photo__block" style="max-width: {{.MaxWidth}}px">
        <img src="{{.URL}}"{{with .RetinaURL}} srcset="{{.}} 2x"{{end}}>
    </div>
    {{- end}}
    <div class="item__short">{{.Short}}</div>
    {{.Text}}
</article>
{{- end}}
{{define "feed_card" -}}
<div class="feed_card">{{if .PhotoURL}}<a href="{{.URL}}"><img src="{{.PhotoURL}}"{{if .Retina}} srcset="{{.Retina}} 2x"{{end}} alt=""></a>{{end}}<span class="feed_card__date">{{.NewsDate}}</span><a href="{{.URL}}" class="feed_card__title">{{.Name}}</a><div class="feed_card__short">{{.Short}}</div></div>
{{- end}}`

	assets := map[string]string{
		"public.css": "/assets/public.abc123.css",
		"public.js":  "/assets/public.def456.js",
	}
	assetFn := func(name string) string { return assets[name] }
	stdTpl := template.Must(template.New("portal").Funcs(template.FuncMap{
		"asset": assetFn,
	}).Parse(stdTplSrc))
	pt := &portalTemplates{asset: assetFn}

	type stdPageView struct {
		Title   string
		AdCodes template.JS
	}
	type stdFeedCard struct {
		URL      string
		Name     string
		NewsDate string
		Short    template.HTML
		PhotoURL string
		Retina   string
	}
	type stdArticleView struct {
		Page        stdPageView
		Item        portalArticle
		Short       template.HTML
		Text        template.HTML
		SinglePhoto *portalSinglePhoto
		Related     []stdFeedCard
	}

	toStd := func(v *portalArticleView) stdArticleView {
		var adBuf tpl.Writer
		adBuf.JSON(v.Page.AdCodes)
		rel := make([]stdFeedCard, len(v.Related))
		for i, r := range v.Related {
			rel[i] = stdFeedCard{
				URL: r.URL, Name: r.Name, NewsDate: r.NewsDate,
				Short: template.HTML(r.Short), PhotoURL: r.PhotoURL, Retina: r.Retina,
			}
		}
		return stdArticleView{
			Page:        stdPageView{Title: v.Page.Title, AdCodes: template.JS(adBuf.String())},
			Item:        v.Item,
			Short:       template.HTML(v.Short),
			Text:        template.HTML(v.Text),
			SinglePhoto: v.SinglePhoto,
			Related:     rel,
		}
	}

	cases := []struct {
		name  string
		photo *portalSinglePhoto
	}{
		{"no_photo", nil},
		{"single_photo", &portalSinglePhoto{URL: "/p/r800x500,q80/demo.jpg", MaxWidth: 800}},
		{"single_photo_retina", &portalSinglePhoto{
			URL:       "/p/r800x500,q80/demo.jpg",
			RetinaURL: "/images/tag/r1600x900,q45,p2/demo.jpg",
			MaxWidth:  800,
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := makePortalArticleView(tc.photo)
			stdView := toStd(view)

			var want bytes.Buffer
			if err := stdTpl.ExecuteTemplate(&want, "article", stdView); err != nil {
				t.Fatalf("stdlib ExecuteTemplate: %v", err)
			}

			mem := tpl.Acquire()
			pt.Article(mem, view)
			gotMem := mem.String()
			mem.Release()

			var stream bytes.Buffer
			if err := tpl.WriteStream(&stream, pt.Article, view); err != nil {
				t.Fatalf("WriteStream: %v", err)
			}

			if gotMem != want.String() {
				t.Fatalf("in-memory mismatch:\ngot:\n%s\nwant:\n%s", gotMem, want.String())
			}
			if stream.String() != want.String() {
				t.Fatalf("stream mismatch:\ngot:\n%s\nwant:\n%s", stream.String(), want.String())
			}

			var wantBody bytes.Buffer
			if err := stdTpl.ExecuteTemplate(&wantBody, "article_body", stdView); err != nil {
				t.Fatalf("stdlib article_body: %v", err)
			}
			if gotBody := tpl.RenderString(pt.ArticleBody, view); gotBody != wantBody.String() {
				t.Fatalf("article_body mismatch:\ngot:\n%s\nwant:\n%s", gotBody, wantBody.String())
			}
		})
	}
}

// --- Zero-alloc regression tests with warmed pool ---

// noStringWriter implements only io.Writer (not io.StringWriter), modeling
// wrapped http.ResponseWriters that do not forward WriteString.
type noStringWriter struct {
	n     int
	calls int
}

func (w *noStringWriter) Write(p []byte) (int, error) {
	w.calls++
	w.n += len(p)
	return len(p), nil
}

func TestWarmPoolZeroAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool randomly drops entries under -race")
	}

	itemPage := makeNewsItemPage()
	archive40 := makeArchivePage(40)
	archive500 := makeArchivePage(500)
	assets := map[string]string{
		"public.css": "/assets/public.abc123.css",
		"public.js":  "/assets/public.def456.js",
	}
	pt := &portalTemplates{asset: func(name string) string { return assets[name] }}
	article := makePortalArticleView(&portalSinglePhoto{
		URL:       "/p/r800x500,q80/demo.jpg",
		RetinaURL: "/images/tag/r1600x900,q45,p2/demo.jpg",
		MaxWidth:  800,
	})
	feed25 := makeFeedCards(25)

	checkZero := func(name string, fn func()) {
		t.Helper()
		fn()
		allocs := testing.AllocsPerRun(50, fn)
		if allocs != 0 {
			t.Fatalf("%s: allocs/run = %.1f, want 0", name, allocs)
		}
	}

	var dst noStringWriter
	checkZero("news_item_stream_no_string_writer", func() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderNewsItem, itemPage); err != nil {
			t.Fatal(err)
		}
	})
	if dst.calls != 1 {
		t.Fatalf("small news item write calls = %d, want 1", dst.calls)
	}

	checkZero("archive40_stream_scratch", func() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderArchiveScratch, archive40); err != nil {
			t.Fatal(err)
		}
	})

	checkZero("archive500_stream", func() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderArchiveScratch, archive500); err != nil {
			t.Fatal(err)
		}
	})

	checkZero("portal_article_memory", func() {
		dst.n, dst.calls = 0, 0
		tw := tpl.Acquire()
		pt.Article(tw, article)
		if _, err := tw.WriteTo(&dst); err != nil {
			t.Fatal(err)
		}
		tw.Release()
	})

	checkZero("portal_feed25_memory", func() {
		dst.n, dst.calls = 0, 0
		tw := tpl.Acquire()
		for i := range feed25 {
			pt.FeedCard(tw, &feed25[i])
		}
		if _, err := tw.WriteTo(&dst); err != nil {
			t.Fatal(err)
		}
		tw.Release()
	})

	checkZero("float_query_and_uppercase_url_scheme", func() {
		tw := tpl.Acquire()
		tw.FloatQuery(1e20)
		tw.FloatQuery(float32(1e20))
		tw.URLAttr("HTTPS://example.test/?a=1")
		tw.Release()
	})
}

// --- Permanent Benchmarks ---

func BenchmarkNewsItem_Stream_NoStringWriter(b *testing.B) {
	page := makeNewsItemPage()
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderNewsItem, page); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkArchive40_Stream_Scratch(b *testing.B) {
	page := makeArchivePage(40)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderArchiveScratch, page); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkArchive40_Stream_StringHelpers(b *testing.B) {
	page := makeArchivePage(40)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderArchiveStrings, page); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkArchive300_Stream(b *testing.B) {
	page := makeArchivePage(300)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderArchiveScratch, page); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkArchive300_Memory256KCap(b *testing.B) {
	page := makeArchivePage(300)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		tw := tpl.Acquire()
		renderArchiveScratch(tw, page)
		if _, err := tw.WriteTo(&dst); err != nil {
			b.Fatal(err)
		}
		tw.Release()
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkArchive500_Stream(b *testing.B) {
	page := makeArchivePage(500)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		if err := tpl.WriteStream(&dst, renderArchiveScratch, page); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkArchive500_Memory256KCap(b *testing.B) {
	page := makeArchivePage(500)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		tw := tpl.Acquire()
		renderArchiveScratch(tw, page)
		if _, err := tw.WriteTo(&dst); err != nil {
			b.Fatal(err)
		}
		tw.Release()
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkPortalArticle_Memory(b *testing.B) {
	assets := map[string]string{
		"public.css": "/assets/public.abc123.css",
		"public.js":  "/assets/public.def456.js",
	}
	pt := &portalTemplates{asset: func(name string) string { return assets[name] }}
	view := makePortalArticleView(&portalSinglePhoto{
		URL:       "/p/r800x500,q80/demo.jpg",
		RetinaURL: "/images/tag/r1600x900,q45,p2/demo.jpg",
		MaxWidth:  800,
	})
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		tw := tpl.Acquire()
		pt.Article(tw, view)
		if _, err := tw.WriteTo(&dst); err != nil {
			b.Fatal(err)
		}
		tw.Release()
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkFeed25_Memory(b *testing.B) {
	assets := map[string]string{
		"public.css": "/assets/public.abc123.css",
		"public.js":  "/assets/public.def456.js",
	}
	pt := &portalTemplates{asset: func(name string) string { return assets[name] }}
	items := makeFeedCards(25)
	var dst noStringWriter
	b.ReportAllocs()
	for b.Loop() {
		dst.n, dst.calls = 0, 0
		tw := tpl.Acquire()
		for i := range items {
			pt.FeedCard(tw, &items[i])
		}
		if _, err := tw.WriteTo(&dst); err != nil {
			b.Fatal(err)
		}
		tw.Release()
	}
	b.ReportMetric(float64(dst.n), "html-B/op")
}

func BenchmarkFeed25_StdlibHTMLTemplate(b *testing.B) {
	const src = `{{range .}}<div class="feed_card">{{if .PhotoURL}}<a href="{{.URL}}"><img src="{{.PhotoURL}}"{{if .Retina}} srcset="{{.Retina}} 2x"{{end}} alt=""></a>{{end}}<span class="feed_card__date">{{.NewsDate}}</span><a href="{{.URL}}" class="feed_card__title">{{.Name}}</a><div class="feed_card__short">{{.Short}}</div></div>{{end}}`
	stdTpl := template.Must(template.New("feed").Parse(src))
	type stdCard struct {
		URL, Name, NewsDate string
		Short               template.HTML
		PhotoURL, Retina    string
	}
	raw := makeFeedCards(25)
	items := make([]stdCard, len(raw))
	for i, r := range raw {
		items[i] = stdCard{
			URL: r.URL, Name: r.Name, NewsDate: r.NewsDate,
			Short: template.HTML(r.Short), PhotoURL: r.PhotoURL, Retina: r.Retina,
		}
	}
	var buf bytes.Buffer
	buf.Grow(16 << 10)
	b.ReportAllocs()
	for b.Loop() {
		buf.Reset()
		if err := stdTpl.Execute(&buf, items); err != nil {
			b.Fatal(err)
		}
		_, _ = io.Discard.Write(buf.Bytes())
	}
	b.ReportMetric(float64(buf.Len()), "html-B/op")
}
