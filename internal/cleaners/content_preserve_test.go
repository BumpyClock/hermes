package cleaners

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
)

func TestExtractCleanNodePreservesConfiguredMedia(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<article><p>Article context remains visible.</p><div class="media"><img src="/photo.jpg" width="1" height="1" alt="Article image"></div><script>alert(1)</script></article>`))
	if err != nil {
		t.Fatal(err)
	}
	cleaned := ExtractCleanNode(doc.Find("article"), doc, ContentCleanOptions{
		CleanConditionally: true,
		PreserveMatchers:   []goquery.Matcher{cascadia.MustCompile(".media"), cascadia.MustCompile("script")},
	})
	content, err := cleaned.Html()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(content, "photo.jpg") || strings.Contains(content, "script") {
		t.Fatalf("configured media preservation or mandatory stripping failed: %s", content)
	}
}

func TestExtractCleanNodeKeepsPreservedElements(t *testing.T) {
	const paragraph = `<p>Article context remains visible with enough words to count as text.</p>`
	cases := []struct {
		name, selector, source string
		want                   []string
	}{
		{
			name:     "heading keeps its tag when other h1s are renamed",
			selector: "h1.keep",
			source:   `<article><h1>First</h1><h1 class="keep">Kept heading</h1><h1>Third</h1>` + paragraph + `</article>`,
			want:     []string{`<h1 class="keep">Kept heading</h1>`},
		},
		{
			name:     "heading inside a preserved element keeps its tag",
			selector: ".box",
			source:   `<article>` + paragraph + `<h1>First</h1><section class="box"><h1>Boxed heading</h1></section><h1>Third</h1></article>`,
			want:     []string{`<h1>Boxed heading</h1>`},
		},
		{
			name:     "media-only container keeps a preserved figure",
			selector: ".keep",
			source:   `<article>` + paragraph + `<div><figure class="keep"><img src="photo.jpg"/></figure></div></article>`,
			want:     []string{`<figure class="keep"><img src="photo.jpg"/></figure>`},
		},
		{
			name:     "link-dense container keeps a preserved figure",
			selector: ".keep",
			source:   `<article>` + paragraph + `<div><a href="/more">More stories from the archive</a><figure class="keep"><img src="photo.jpg"/></figure></div></article>`,
			want:     []string{`<figure class="keep"><img src="photo.jpg"/></figure>`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(tc.source + `<div class="junk"><a href="/ad">Advertisement</a></div>`))
			if err != nil {
				t.Fatal(err)
			}
			article := doc.Find("article")
			article.AppendSelection(doc.Find(".junk"))
			content, err := ExtractCleanNode(article, doc, ContentCleanOptions{
				CleanConditionally: true,
				PreserveMatchers:   []goquery.Matcher{cascadia.MustCompile(tc.selector)},
			}).Html()
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(content, want) {
					t.Fatalf("preserved element missing %q: %s", want, content)
				}
			}
			if strings.Contains(content, "Advertisement") {
				t.Fatalf("preservation protected an unrelated container: %s", content)
			}
		})
	}
}

func TestExtractCleanNodeStrippedPreservedElementDoesNotKeepItsContainer(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<article><p>Article context remains visible with enough words to count as text.</p><div class="wrapper"><script>alert(1)</script></div></article>`))
	if err != nil {
		t.Fatal(err)
	}
	content, err := ExtractCleanNode(doc.Find("article"), doc, ContentCleanOptions{
		CleanConditionally: true,
		PreserveMatchers:   []goquery.Matcher{cascadia.MustCompile("script")},
	}).Html()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, "wrapper") || strings.Contains(content, "alert") {
		t.Fatalf("stripped script kept its container: %s", content)
	}
}
