package utils

import (
	"strings"
	"testing"
)

func TestUpdateSVGString_BasicSVG(t *testing.T) {
	svg := `<svg width="100" height="100" xmlns="http://www.w3.org/2000/svg"><rect width="50" height="50"/></svg>`
	result, err := UpdateSVGString(svg, 200, 200, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result, XMLTAG) {
		t.Error("expected XML header in result")
	}
}

func TestUpdateSVGString_SkipHeader(t *testing.T) {
	svg := `<svg width="100" height="100" xmlns="http://www.w3.org/2000/svg"><rect/></svg>`
	result, err := UpdateSVGString(svg, 200, 200, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(result, XMLTAG) {
		t.Error("expected no XML header when skipHeader=true")
	}
}

func TestUpdateSVGString_NoWidthHeight(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`
	result, err := UpdateSVGString(svg, 300, 400, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == "" {
		t.Error("expected non-empty result")
	}
}

func TestUpdateSVGString_EmptyString(t *testing.T) {
	result, err := UpdateSVGString("", 100, 100, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Empty input produces empty output (no XML header added)
	if result != "" {
		t.Errorf("expected empty result for empty input, got %q", result)
	}
}

func TestUpdateSVGString_InvalidXML(t *testing.T) {
	svg := `<svg><not closed`
	_, err := UpdateSVGString(svg, 100, 100, false)
	if err == nil {
		t.Error("expected error for invalid XML")
	}
}

// Filtering xmlns out of a nested element's attributes keeps every other
// attribute exactly once. (encoding/xml re-declares the element's namespace
// from its Name.Space when encoding, so the output still carries xmlns.)
func TestUpdateSVGString_NestedXmlnsKeepsOtherAttrs(t *testing.T) {
	svg := `<svg width="100" height="100" xmlns="http://www.w3.org/2000/svg"><g xmlns="http://www.w3.org/2000/svg" id="layer" fill="red" stroke="blue"><rect/></g></svg>`
	result, err := UpdateSVGString(svg, 200, 200, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	start := strings.Index(result, "<g")
	end := strings.Index(result[start:], ">")
	g := result[start : start+end]
	for _, want := range []string{`id="layer"`, `fill="red"`, `stroke="blue"`} {
		if strings.Count(g, want) != 1 {
			t.Errorf("nested element %q: want %s exactly once", g, want)
		}
	}
	if strings.Count(g, "xmlns=") > 1 {
		t.Errorf("nested element %q declares xmlns more than once", g)
	}
}

func TestUpdateSVGString_DoesNotRepeatProlog(t *testing.T) {
	const decl = `<?xml version="1.0" encoding="UTF-8"?>`
	const root = `<svg xmlns="http://www.w3.org/2000/svg"></svg>`
	const doctype = `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">`

	for name, input := range map[string]string{
		"xml declaration":   decl + "\n" + root,
		"doctype":           doctype + "\n" + root,
		"both":              decl + "\n" + doctype + "\n" + root,
		"byte order mark":   "\ufeff" + root,
		"mark, declaration": "\ufeff" + decl + root,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := UpdateSVGString(input, 200, 200, false)
			if err != nil {
				t.Fatalf("UpdateSVGString() returned error: %v", err)
			}
			rest, found := strings.CutPrefix(result, XMLTAG)
			if !found {
				t.Fatalf("result does not start with the header: %q", result)
			}
			for _, unwanted := range []string{"<?xml", "<!DOCTYPE", "\ufeff"} {
				if strings.Contains(rest, unwanted) {
					t.Errorf("%q repeated after the header: %q", unwanted, result)
				}
			}
		})
	}
}

func TestUpdateSVGString_SkipHeaderKeepsByteOrderMark(t *testing.T) {
	const input = "\ufeff" + `<svg xmlns="http://www.w3.org/2000/svg"></svg>`

	result, err := UpdateSVGString(input, 200, 200, true)
	if err != nil {
		t.Fatalf("UpdateSVGString() returned error: %v", err)
	}
	if !strings.HasPrefix(result, "\ufeff<svg") {
		t.Errorf("byte order mark not kept: %q", result)
	}
}
