package hermes

import (
	"context"
	"strings"
	"testing"
)

func TestDefinitionsAttributeWriteChargesKeyBytes(t *testing.T) {
	support := DefinitionCapabilities()
	longName := strings.Repeat("a", support.MaxStringBytes)
	source := "<article>" + strings.Repeat("<p>Article value.</p>", support.MaxTransformWork/(support.MaxStringBytes+1)+2) + "</article>"
	// Charging every generated attribute key exhausts the work budget.
	requireGenericFallback(t, `    - target: descendants
      selector: p
      attribute.set: {name: `+longName+`, value: ""}
`, source)
}

func TestDefinitionsSmallAttributeWritesRemainValid(t *testing.T) {
	definitions := transformDefinitions(t, `    - target: descendants
      selector: p
      attribute.set: {name: data-safe, value: ""}
    - target: descendants
      selector: p
      element.rename: {tag: blockquote}
`)
	source := "<article>" + strings.Repeat("<p>Small attribute value.</p>", 256) + "</article>"
	r, err := New(WithDefinitions(definitions)).ParseHTML(context.Background(), source, "https://93.184.216.34/story")
	if err != nil || strings.Count(r.Content, "<blockquote>") != 256 {
		t.Fatalf("small bounded attributes no longer pass: result=%v error=%v", r, err)
	}
}
