package parser

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/BumpyClock/hermes/internal/definitions"
)

func TestUnmatchedDefinitionsUseGenericExtraction(t *testing.T) {
	source := `<article><h1>BBC generic fallback</h1><p>A meaningful report provides enough factual text for generic extraction without any compiled site definition.</p></article>`
	// The hostname is the point of this test, so skip the DNS-based URL validation.
	const targetURL = "https://www.bbc.com/news/article"
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	r := parseCanonicalFixture(t, nil, source, targetURL, parsedURL, "html")
	if r.ExtractorUsed != "" || !strings.Contains(r.Content, "meaningful report") {
		t.Fatalf("definition snapshot did not fall back to generic extraction: %+v", r)
	}
}

func TestOverLimitDefinitionReportsGenericExtractor(t *testing.T) {
	snapshot, err := definitions.LoadFiles(map[string][]byte{"site.yaml": []byte(`schema: 1
site: limited
hosts: [93.184.216.34]
metadata:
  title: [{text: .rule-title}]
content:
  groups: [[article]]
  default_cleaner: false
  transforms:
    - target: descendants
      selector: p
      element.rename: {tag: blockquote}
`)})
	if err != nil {
		t.Fatal(err)
	}
	const targetURL = "https://93.184.216.34/story"
	parse := func(source string, snapshot *definitions.Snapshot) *Result {
		t.Helper()
		result, parseErr := New().ParseHTMLWithContext(context.Background(), source, targetURL,
			&ParserOptions{Definitions: snapshot, Fallback: true, ContentType: "html"})
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		return result
	}
	article := func(paragraphs int) string {
		return `<title>Generic headline</title><div class="rule-title">Rule headline</div><article>` +
			strings.Repeat("<p>A paragraph of reported detail gives extraction enough article text to select.</p>", paragraphs) + `</article>`
	}

	applied := parse(article(3), snapshot)
	if applied.ExtractorUsed != "definition:limited" || applied.Title != "Rule headline" {
		t.Fatalf("rule did not apply below the limits: extractor=%q title=%q", applied.ExtractorUsed, applied.Title)
	}

	source := article(definitions.MaxContentNodes/2 + 1)
	fallback, generic := parse(source, snapshot), parse(source, nil)
	if fallback.ExtractorUsed != "" || fallback.Title != "Generic headline" {
		t.Fatalf("over-limit rule still reported: extractor=%q title=%q", fallback.ExtractorUsed, fallback.Title)
	}
	if !reflect.DeepEqual(fallback, generic) {
		t.Fatalf("over-limit result differs from generic extraction: words %d and %d, content bytes %d and %d",
			fallback.WordCount, generic.WordCount, len(fallback.Content), len(generic.Content))
	}
}
