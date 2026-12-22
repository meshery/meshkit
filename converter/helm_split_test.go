package converter

import (
	"strings"
	"testing"
)

// doc returns a YAML document of exactly n bytes, ending in a newline.
func doc(name string, n int) string {
	head := "name: " + name + "\ndata: "
	return head + strings.Repeat("x", n-len(head)-1) + "\n"
}

func TestSplitManifest(t *testing.T) {
	a, b, c := doc("a", 40), doc("b", 40), doc("c", 40)
	join := func(docs ...string) string { return strings.Join(docs, "---\n") }

	tests := []struct {
		name     string
		manifest string
		limit    int
		want     []string
	}{
		{"empty", "", 100, []string{""}},
		{"fits", join(a, b), 100, []string{join(a, b)}},
		{"exactly the limit", join(a, b), len(join(a, b)), []string{join(a, b)}},
		{"one byte over the limit", join(a, b), len(join(a, b)) - 1, []string{a, "---\n" + b}},
		{"packs as many documents as fit", join(a, b, c), 100, []string{join(a, b), "---\n" + c}},
		{"one document per piece", join(a, b, c), 50, []string{a, "---\n" + b, "---\n" + c}},
		{"first document over the limit stays whole", join(doc("big", 90), b), 50, []string{doc("big", 90), "---\n" + b}},
		{"last document over the limit stays whole", join(a, doc("big", 90)), 50, []string{a, "---\n" + doc("big", 90)}},
		{"no separator, over the limit", doc("big", 90), 50, []string{doc("big", 90)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := splitManifest(tc.manifest, tc.limit)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d pieces, want %d: %q", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("piece %d = %q, want %q", i, got[i], tc.want[i])
				}
			}
			if strings.Join(got, "") != tc.manifest {
				t.Errorf("pieces do not add up to the manifest")
			}
		})
	}
}
