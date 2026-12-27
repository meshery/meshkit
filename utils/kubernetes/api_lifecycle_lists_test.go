package kubernetes

import (
	"bytes"
	"strings"
	"testing"

	"github.com/meshery/meshkit/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
)

func TestCheckDeprecatedAPIsTypedListItemTypes(t *testing.T) {
	tests := []struct {
		name           string
		item           string
		wantAPIVersion string
		wantKind       string
		wantStatus     APILifecycleStatus
	}{
		{"both omitted", `{"metadata":{"name":"sample","namespace":"apps"}}`, "v1", "Pod", APILifecycleCurrent},
		{"explicit type preserved", `{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"sample","namespace":"apps"}}`, "example.com/v1", "Widget", APILifecycleUnchecked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte(`{"apiVersion":"v1","kind":"PodList","items":[` + tt.item + `]}`)
			original := append([]byte(nil), raw...)
			report, err := CheckDeprecatedAPIs(raw, "1.22")
			if err != nil {
				t.Fatalf("CheckDeprecatedAPIs() error: %v", err)
			}
			if len(report.Findings) != 1 {
				t.Fatalf("Findings = %+v, want one item", report.Findings)
			}
			got := report.Findings[0]
			if got.APIVersion != tt.wantAPIVersion || got.Kind != tt.wantKind || got.Status != tt.wantStatus || got.Name != "sample" || got.Namespace != "apps" || got.DocumentIndex != 1 {
				t.Errorf("unexpected finding: %+v", got)
			}
			if !bytes.Equal(raw, original) {
				t.Fatal("input bytes were mutated")
			}
		})
	}
}

func TestCheckDeprecatedAPIsNestedTypedList(t *testing.T) {
	raw := []byte(`apiVersion: v1
kind: List
items:
  - apiVersion: batch/v1beta1
    kind: CronJobList
    items:
      - metadata:
          name: legacy-job
          namespace: ops
`)
	report, err := CheckDeprecatedAPIs(raw, "1.25")
	if err != nil {
		t.Fatalf("CheckDeprecatedAPIs() error: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("Findings = %+v, want one CronJob", report.Findings)
	}
	got := report.Findings[0]
	if got.APIVersion != "batch/v1beta1" || got.Kind != "CronJob" || got.Name != "legacy-job" || got.Namespace != "ops" || got.Status != APILifecycleRemoved || got.DocumentIndex != 1 {
		t.Errorf("unexpected finding: %+v", got)
	}
}

func TestCheckDeprecatedAPIsListItemsRequireCompleteType(t *testing.T) {
	tests := []struct {
		name     string
		listKind string
		item     string
	}{
		{"generic list cannot infer type", "List", `{"metadata":{"name":"sample"}}`},
		{"typed item missing apiVersion", "PodList", `{"kind":"Pod","metadata":{"name":"sample"}}`},
		{"typed item missing kind", "PodList", `{"apiVersion":"v1","metadata":{"name":"sample"}}`},
		{"typed item non-string fields", "PodList", `{"apiVersion":123,"kind":false}`},
		{"typed item null apiVersion", "PodList", `{"apiVersion":null}`},
		{"typed item null kind", "PodList", `{"kind":null}`},
		{"typed item empty fields", "PodList", `{"apiVersion":"","kind":""}`},
		{"typed item blank apiVersion", "PodList", `{"apiVersion":" ","kind":"Pod"}`},
		{"typed item blank kind", "PodList", `{"apiVersion":"v1","kind":" "}`},
		{"typed item empty group", "PodList", `{"apiVersion":"/v1","kind":"Pod"}`},
		{"typed item padded version", "PodList", `{"apiVersion":"v1 ","kind":"Pod"}`},
		{"typed item padded kind", "PodList", `{"apiVersion":"v1","kind":"Pod "}`},
		{"typed item whitespace in group", "PodList", `{"apiVersion":"example .com/v1","kind":"Widget"}`},
		{"typed item whitespace in kind", "PodList", `{"apiVersion":"v1","kind":"P\u00a0od"}`},
		{"nested typed item empty group", "List", `{"apiVersion":"v1","kind":"PodList","items":[{"apiVersion":"/v1","kind":"Pod"}]}`},
		{"nested typed item blank kind", "List", `{"apiVersion":"v1","kind":"PodList","items":[{"apiVersion":"v1","kind":"\t"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte(`{"apiVersion":"v1","kind":"` + tt.listKind + `","items":[` + tt.item + `]}`)
			_, err := CheckDeprecatedAPIs(raw, "1.22")
			if err == nil {
				t.Fatal("expected required-GVK error")
			}
			if errors.GetCode(err) != ErrDecodeManifestLifecycleCode || !strings.Contains(err.Error(), "document 1") || !strings.Contains(err.Error(), "list item 1") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestCheckDeprecatedAPIsIgnoresHostRegistration(t *testing.T) {
	hostScheme := runtime.NewScheme()
	if err := scheme.AddToScheme(hostScheme); err != nil {
		t.Fatal(err)
	}
	originalScheme := scheme.Scheme
	scheme.Scheme = hostScheme
	t.Cleanup(func() { scheme.Scheme = originalScheme })

	tests := []struct {
		name     string
		manifest string
		kind     string
	}{
		{"typed children", `{"apiVersion":"example.com/v1","kind":"WidgetList","metadata":{"name":"custom"},"items":[{"apiVersion":"v1","kind":"Pod","metadata":{"name":"child"}}]}`, "WidgetList"},
		{"untyped children", `{"apiVersion":"example.com/v1","kind":"WidgetList","metadata":{"name":"custom"},"items":[{"metadata":{"name":"child"}}]}`, "WidgetList"},
		{"empty list", `{"apiVersion":"example.com/v1","kind":"WidgetList","metadata":{"name":"custom"},"items":[]}`, "WidgetList"},
		{"object items in custom resource", `{"apiVersion":"example.com/v1","kind":"WidgetList","metadata":{"name":"custom"},"items":{}}`, "WidgetList"},
		{"individual custom resource", `{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"custom"}}`, "Widget"},
	}
	for _, phase := range []string{"unregistered", "registered"} {
		if phase == "registered" {
			for _, kind := range []string{"Widget", "WidgetList"} {
				hostScheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: kind}, &unstructured.Unstructured{})
			}
		}
		t.Run(phase, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					report, err := CheckDeprecatedAPIs([]byte(tt.manifest), "1.22")
					if err != nil {
						t.Fatalf("CheckDeprecatedAPIs() error: %v", err)
					}
					if len(report.Findings) != 1 {
						t.Fatalf("Findings = %+v, want one unchecked custom resource", report.Findings)
					}
					got := report.Findings[0]
					if got.APIVersion != "example.com/v1" || got.Kind != tt.kind || got.Name != "custom" || got.Status != APILifecycleUnchecked || got.DocumentIndex != 1 {
						t.Errorf("unexpected finding: %+v", got)
					}
				})
			}
		})
	}
}

func TestCheckDeprecatedAPIsUnknownListVersion(t *testing.T) {
	raw := []byte(`{"apiVersion":"v2","kind":"List","metadata":{"name":"unknown-list"},"items":[{"apiVersion":"extensions/v1beta1","kind":"Ingress","metadata":{"name":"legacy"}}]}`)
	report, err := CheckDeprecatedAPIs(raw, "1.22")
	if err != nil {
		t.Fatalf("CheckDeprecatedAPIs() error: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("Findings = %+v, want one unchecked wrapper", report.Findings)
	}
	got := report.Findings[0]
	if got.APIVersion != "v2" || got.Kind != "List" || got.Name != "unknown-list" || got.Status != APILifecycleUnchecked {
		t.Errorf("unexpected finding: %+v", got)
	}
}

func TestCheckDeprecatedAPIsListItemsValidation(t *testing.T) {
	tests := []struct {
		name      string
		value     string
		wantError bool
	}{
		{"object", `{}`, true},
		{"string", `"invalid"`, true},
		{"number", `1`, true},
		{"boolean", `false`, true},
		{"null", `null`, false},
		{"empty array", `[]`, false},
		{"omitted", "", false},
	}
	for _, kind := range []string{"List", "PodList"} {
		t.Run(kind, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					manifest := `{"apiVersion":"v1","kind":"` + kind + `"`
					if tt.value != "" {
						manifest += `,"items":` + tt.value
					}
					manifest += `}`
					report, err := CheckDeprecatedAPIs([]byte(manifest), "1.22")
					if tt.wantError {
						if err == nil {
							t.Fatalf("CheckDeprecatedAPIs() report = %+v, want decode error", report)
						}
						if errors.GetCode(err) != ErrDecodeManifestLifecycleCode || !strings.Contains(err.Error(), "document 1") {
							t.Fatalf("unexpected error: %v", err)
						}
						return
					}
					if err != nil {
						t.Fatalf("CheckDeprecatedAPIs() error: %v", err)
					}
					if len(report.Findings) != 0 {
						t.Fatalf("Findings = %+v, want no findings for empty list", report.Findings)
					}
				})
			}
		})
	}
}

func TestCheckDeprecatedAPIsDiscoveryListsRetainFindings(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		wantKind string
	}{
		{"resource discovery", `{"apiVersion":"v1","kind":"APIResourceList","groupVersion":"v1","resources":[]}`, "APIResourceList"},
		{"group discovery", `{"apiVersion":"v1","kind":"APIGroupList","groups":[]}`, "APIGroupList"},
		{"resource discovery with unrelated items", `{"apiVersion":"v1","kind":"APIResourceList","groupVersion":"v1","resources":[],"items":[]}`, "APIResourceList"},
		{"group discovery with unrelated items", `{"apiVersion":"v1","kind":"APIGroupList","groups":[],"items":{}}`, "APIGroupList"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report, err := CheckDeprecatedAPIs([]byte(tt.manifest), "1.34")
			if err != nil {
				t.Fatalf("CheckDeprecatedAPIs() error: %v", err)
			}
			if len(report.Findings) != 1 {
				t.Fatalf("Findings = %+v, want one discovery-object finding", report.Findings)
			}
			got := report.Findings[0]
			if got.APIVersion != "v1" || got.Kind != tt.wantKind || got.Status != APILifecycleCurrent || got.DocumentIndex != 1 {
				t.Errorf("unexpected finding: %+v", got)
			}
		})
	}
}
