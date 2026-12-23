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
