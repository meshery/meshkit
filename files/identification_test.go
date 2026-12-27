package files

import (
	"testing"

	"github.com/meshery/schemas/models/core"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestParseFileAsKubernetesManifest_CustomResource(t *testing.T) {
	crYAML := `apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: my-repo
  namespace: flux-system
spec:
  interval: 1m
  url: https://github.com/example/repo
`

	objects, err := ParseFileAsKubernetesManifest(SanitizedFile{
		FileExt:  ".yaml",
		FileName: "gitrepository.yaml",
		RawData:  []byte(crYAML),
	})
	if err != nil {
		t.Fatalf("ParseFileAsKubernetesManifest returned unexpected error: %v", err)
	}

	if len(objects) != 1 {
		t.Errorf("len(objects) = %d, want 1", len(objects))
	}
	for i, obj := range objects {
		if obj == nil {
			t.Errorf("objects[%d] is nil", i)
		}
	}
	if len(objects) > 0 && objects[0] != nil {
		wantGVK := schema.GroupVersionKind{
			Group:   "source.toolkit.fluxcd.io",
			Version: "v1",
			Kind:    "GitRepository",
		}
		if gotGVK := objects[0].GetObjectKind().GroupVersionKind(); gotGVK != wantGVK {
			t.Errorf("objects[0] GVK = %v, want %v", gotGVK, wantGVK)
		}
	}
}

func TestParseFileAsKubernetesManifest_MixedWithEmptyDocument(t *testing.T) {
	mixedYAML := `apiVersion: v1
kind: ConfigMap
metadata:
  name: my-config
data:
  key: value
---
---
apiVersion: example.io/v1alpha1
kind: Widget
metadata:
  name: my-widget
spec:
  size: large
`

	objects, err := ParseFileAsKubernetesManifest(SanitizedFile{
		FileExt:  ".yaml",
		FileName: "mixed.yaml",
		RawData:  []byte(mixedYAML),
	})
	if err != nil {
		t.Fatalf("ParseFileAsKubernetesManifest returned unexpected error: %v", err)
	}

	if len(objects) != 2 {
		t.Errorf("len(objects) = %d, want 2", len(objects))
	}
	for i, obj := range objects {
		if obj == nil {
			t.Errorf("objects[%d] is nil", i)
		}
	}

	wantGVKs := []schema.GroupVersionKind{
		{Group: "", Version: "v1", Kind: "ConfigMap"},
		{Group: "example.io", Version: "v1alpha1", Kind: "Widget"},
	}
	if len(objects) == len(wantGVKs) {
		for i, wantGVK := range wantGVKs {
			if objects[i] == nil {
				continue
			}
			if gotGVK := objects[i].GetObjectKind().GroupVersionKind(); gotGVK != wantGVK {
				t.Errorf("objects[%d] GVK = %v, want %v", i, gotGVK, wantGVK)
			}
		}
	}
}

func TestIdentifyFile_CustomResource(t *testing.T) {
	crYAML := `apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: my-repo
  namespace: flux-system
spec:
  interval: 1m
  url: https://github.com/example/repo
`

	identified, err := IdentifyFile(SanitizedFile{
		FileExt:  ".yaml",
		FileName: "gitrepository.yaml",
		RawData:  []byte(crYAML),
	})
	if err != nil {
		t.Fatalf("IdentifyFile returned unexpected error: %v", err)
	}
	if identified.Type != core.K8sManifest {
		t.Errorf("identified.Type = %v, want %v", identified.Type, core.K8sManifest)
	}

	objects, ok := identified.ParsedFile.([]runtime.Object)
	if !ok {
		t.Fatalf("identified.ParsedFile has type %T, want []runtime.Object", identified.ParsedFile)
	}
	if len(objects) != 1 {
		t.Errorf("len(objects) = %d, want 1", len(objects))
	}
	for i, obj := range objects {
		if obj == nil {
			t.Errorf("objects[%d] is nil", i)
		}
	}
	if len(objects) > 0 && objects[0] != nil {
		wantGVK := schema.GroupVersionKind{
			Group:   "source.toolkit.fluxcd.io",
			Version: "v1",
			Kind:    "GitRepository",
		}
		if gotGVK := objects[0].GetObjectKind().GroupVersionKind(); gotGVK != wantGVK {
			t.Errorf("objects[0] GVK = %v, want %v", gotGVK, wantGVK)
		}
	}
}
