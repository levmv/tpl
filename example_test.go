package tpl_test

import (
	"bytes"
	"fmt"
	"strconv"

	"github.com/levmv/tpl"
)

func ExampleAcquire() {
	tw := tpl.Acquire()
	defer tw.Release()

	tw.Raw("<h1>")
	tw.HTML("News & Updates")
	tw.Raw("</h1>")

	fmt.Println(tw.String())
	// Output: <h1>News &amp; Updates</h1>
}

func ExampleWriteStream() {
	type page struct {
		Title string
		Page  int
	}
	render := func(tw *tpl.Writer, p *page) {
		tw.Raw(`<a href="/search?q=`)
		tw.URLQuery(p.Title)
		tw.Raw(`&page=`)
		tw.Int(p.Page)
		tw.Raw(`">`)
		tw.HTML(p.Title)
		tw.Raw(`</a>`)
	}

	var buf bytes.Buffer
	if err := tpl.WriteStream(&buf, render, &page{Title: "go & html", Page: 2}); err != nil {
		panic(err)
	}
	fmt.Println(buf.String())
	// Output: <a href="/search?q=go+%26+html&page=2">go &amp; html</a>
}

func ExampleMarshalJSON() {
	payload, err := tpl.MarshalJSON(map[string]string{
		"note": "</script><script>alert(1)</script>",
	})
	if err != nil {
		panic(err)
	}

	var tw tpl.Writer
	tw.Raw(`<script type="application/json">`)
	tw.JSON(payload)
	tw.Raw(`</script>`)

	fmt.Println(tw.String())
	// Output: <script type="application/json">{"note":"\u003c/script\u003e\u003cscript\u003ealert(1)\u003c/script\u003e"}</script>
}

func ExampleScratch() {
	itemURL := func(dst tpl.Scratch, id int64) []byte {
		dst = append(dst, "/items/"...)
		return strconv.AppendInt(dst, id, 10)
	}

	tw := tpl.Acquire()
	defer tw.Release()

	tw.Raw(`<a href="`)
	tw.URLAttr(itemURL(tw.Scratch(), 42))
	tw.Raw(`">Item</a>`)

	fmt.Println(tw.String())
	// Output: <a href="/items/42">Item</a>
}
