package hermes

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const limitFallbackURL = "https://93.184.216.34/story"

// ruleCompletedStep ends a rule that must not run to completion. A rule that
// finishes wraps its content in a blockquote, which generic extraction of a
// fixture without blockquotes never produces.
const ruleCompletedStep = "    - target: root\n      element.rename: {tag: blockquote}\n"

// requireGenericFallback asserts that a transform rule exceeding a resource
// limit gives Parse and ParseHTML the result of a client without definitions.
func requireGenericFallback(t *testing.T, steps, source string) {
	t.Helper()
	requireSameAsGeneric(t, transformDefinitions(t, steps+ruleCompletedStep), source)
}

func requireSameAsGeneric(t *testing.T, definitions *Definitions, source string, options ...Option) {
	t.Helper()
	transport := WithTransport(definitionTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(source)), Request: r}, nil
	}))
	generic := New(append([]Option{transport}, options...)...)
	limited := New(append([]Option{transport, WithDefinitions(definitions)}, options...)...)
	for _, op := range []string{"Parse", "ParseHTML"} {
		parse := func(c *Client) (*Result, error) {
			if op == "Parse" {
				return c.Parse(context.Background(), limitFallbackURL)
			}
			return c.ParseHTML(context.Background(), source, limitFallbackURL)
		}
		want, err := parse(generic)
		if err != nil {
			t.Fatalf("%s without definitions failed: %v", op, err)
		}
		got, err := parse(limited)
		if err != nil {
			t.Fatalf("%s returned an error instead of generic output: %v", op, err)
		}
		if strings.Contains(got.Content, "<blockquote") {
			t.Fatalf("%s ran the rule to completion instead of exceeding a limit", op)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s differs from generic output:\n got title=%q author=%q date=%v image=%q words=%d content=%d bytes\nwant title=%q author=%q date=%v image=%q words=%d content=%d bytes",
				op, got.Title, got.Author, got.DatePublished, got.LeadImageURL, got.WordCount, len(got.Content),
				want.Title, want.Author, want.DatePublished, want.LeadImageURL, want.WordCount, len(want.Content))
		}
	}
}

// TestDefinitionsCompletedRuleDiffersFromGenericExtraction is the control for
// requireGenericFallback: below the limits, the same final step is visible.
func TestDefinitionsCompletedRuleDiffersFromGenericExtraction(t *testing.T) {
	source := "<article><p>Enough article text stays well below every transform resource limit.</p></article>"
	completed, err := New(WithDefinitions(transformDefinitions(t, ruleCompletedStep))).ParseHTML(context.Background(), source, limitFallbackURL)
	if err != nil {
		t.Fatal(err)
	}
	generic, err := New().ParseHTML(context.Background(), source, limitFallbackURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(completed.Content, "<blockquote") || strings.Contains(generic.Content, "<blockquote") {
		t.Fatalf("completed rule is not distinguishable: rule=%q generic=%q", completed.Content, generic.Content)
	}
}

// limitFallbackDefinitions selects different metadata than generic extraction
// does, so a rule that ran is visible in every compared field.
func limitFallbackDefinitions(t *testing.T, secondStep string) *Definitions {
	t.Helper()
	s, _ := localDefinitions(t, `schema: 1
site: limited
hosts: [93.184.216.34]
metadata:
  title: [{text: .rule-title}]
  author: [{text: .rule-author}]
  date_published: [{attribute: {selector: time.rule-date, name: datetime}}]
  lead_image_url: [{attribute: {selector: img.rule-image, name: src}}]
content:
  groups: [[article]]
  default_cleaner: false
  transforms:
    - target: descendants
      selector: p.lede
      element.rename: {tag: blockquote}
    - target: descendants
      selector: p
      `+secondStep+"\n")
	return s
}

func limitFallbackArticle(filler string) string {
	return `<html lang="en"><head><title>Generic headline</title>
<meta property="og:title" content="Generic headline">
<meta name="dc.creator" content="Generic Author">
<meta property="article:published_time" content="2024-05-06T07:08:09Z">
<meta property="og:image" content="https://93.184.216.34/generic.jpg">
</head><body>
<div class="rule-title">Rule headline</div><div class="rule-author">Rule Author</div>
<time class="rule-date" datetime="2023-01-02T03:04:05Z"></time><img class="rule-image" src="/rule.jpg" alt="Rule image">
<article><p class="lede">The opening paragraph carries enough reported detail, context, and attribution for extraction to treat it as article text.</p>
<p>A second paragraph continues the report with further facts, figures, and quoted sources, so that scoring selects this container.</p>
<p>The closing paragraph summarizes the consequences, and it names what readers should expect to happen next in this story.</p>
` + filler + `</article></body></html>`
}

func TestDefinitionsTransformLimitFallsBackToGenericExtraction(t *testing.T) {
	support := DefinitionCapabilities()
	const replace = "string.replace: {attribute: title, old: a, new: b}"
	definitions := limitFallbackDefinitions(t, replace)
	largeTitle := `<p title="` + strings.Repeat("a", 40000) + `">Filler paragraph.</p>`

	t.Run("rule applies below the limits", func(t *testing.T) {
		source := limitFallbackArticle(`<p title="a">Filler paragraph.</p>`)
		got, err := New(WithDefinitions(definitions)).ParseHTML(context.Background(), source, limitFallbackURL)
		if err != nil {
			t.Fatal(err)
		}
		generic, err := New().ParseHTML(context.Background(), source, limitFallbackURL)
		if err != nil {
			t.Fatal(err)
		}
		if got.Title != "Rule headline" || got.Author != "Rule Author" || got.DatePublished == nil || got.DatePublished.Year() != 2023 ||
			got.LeadImageURL != "https://93.184.216.34/rule.jpg" || !strings.Contains(got.Content, "<blockquote>The opening paragraph") {
			t.Fatalf("rule did not apply below the limits: %+v", got)
		}
		if generic.Title != "Generic headline" || generic.Author != "Generic Author" || generic.DatePublished == nil || generic.DatePublished.Year() != 2024 ||
			generic.LeadImageURL != "https://93.184.216.34/generic.jpg" || generic.WordCount == 0 || strings.Contains(generic.Content, "<blockquote") {
			t.Fatalf("generic extraction no longer differs from the rule in every compared field: %+v", generic)
		}
	})

	tests := []struct{ name, filler string }{
		{"node count", strings.Repeat("<p>Filler paragraph.</p>", support.MaxContentNodes/2+1)},
		{"depth", strings.Repeat("<div>", support.MaxContentDepth+1) + "<p>Filler paragraph.</p>" + strings.Repeat("</div>", support.MaxContentDepth+1)},
		{"value bytes in the second step", `<p title="` + strings.Repeat("a", support.MaxValueBytes+1) + `">Filler paragraph.</p>`},
		// The source costs about 1.2 million units, so the first step renames
		// the lede before the second step's reads and writes exhaust the budget.
		{"work budget in the second step", strings.Repeat(largeTitle, 30)},
		{"work budget before the first step", strings.Repeat(largeTitle, support.MaxTransformWork/40000+2)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source := limitFallbackArticle(test.filler)
			for _, format := range []string{"html", "markdown", "text"} {
				requireSameAsGeneric(t, definitions, source, WithContentType(format))
			}
		})
	}
}

func TestDefinitionsTransformFailureBelowLimitsStillFailsExtraction(t *testing.T) {
	definitions := limitFallbackDefinitions(t, "attribute.copy: {from: data-absent, to: title, required: true}")
	source := limitFallbackArticle("")
	result, err := New(WithDefinitions(definitions)).ParseHTML(context.Background(), source, limitFallbackURL)
	var parseError *ParseError
	var operationError *DefinitionOperationError
	if result != nil || !errors.As(err, &parseError) || parseError.Code != ErrExtract || parseError.Op != "ParseHTML" ||
		!errors.As(err, &operationError) || operationError.Site != "limited" || operationError.Step != 2 {
		t.Fatalf("operation failure did not fail extraction: result=%v error=%v", result, err)
	}
	if errors.Is(err, ErrDefinitionTransformLimit) {
		t.Fatalf("operation failure was reported as a resource limit: %v", err)
	}
}

func TestDefinitionsTransformLimitFallbackKeepsCancellation(t *testing.T) {
	definitions := limitFallbackDefinitions(t, "string.replace: {attribute: title, old: a, new: b}")
	source := limitFallbackArticle(strings.Repeat("<p>Filler paragraph.</p>", DefinitionCapabilities().MaxContentNodes/2+1))
	client := New(WithDefinitions(definitions), WithTransport(definitionTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(source)), Request: r}, nil
	})))
	for _, op := range []string{"Parse", "ParseHTML"} {
		// Cancellation arrives while the over-limit content is still being counted.
		ctx := &attributeScanContext{Context: context.Background(), cancelAt: 300}
		var result *Result
		var err error
		if op == "Parse" {
			result, err = client.Parse(ctx, limitFallbackURL)
		} else {
			result, err = client.ParseHTML(ctx, source, limitFallbackURL)
		}
		var parseError *ParseError
		var operationError *DefinitionOperationError
		if result != nil || !errors.Is(err, context.Canceled) || !errors.As(err, &parseError) || parseError.Code != ErrTimeout || parseError.Op != op || !errors.As(err, &operationError) {
			t.Fatalf("%s did not report cancellation: result=%v error=%v calls=%d", op, result != nil, err, ctx.calls)
		}
	}
}
