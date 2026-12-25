package kubernetes

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/meshery/meshkit/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestCheckDeprecatedAPIsIngressAndCustomGroup(t *testing.T) {
	tests := []struct {
		name            string
		manifest        string
		targetVersion   string
		wantStatus      APILifecycleStatus
		wantGroup       string
		wantVersion     string
		wantKind        string
		wantDeprecated  string
		wantRemoved     string
		wantReplacement *APIGVK
		wantSourceRef   bool
	}{
		{
			name: "extensions/v1beta1 Ingress deprecated in 1.21",
			manifest: `apiVersion: extensions/v1beta1
kind: Ingress
metadata:
  name: legacy-ext-ingress
  namespace: web
`,
			targetVersion:   "1.21",
			wantStatus:      APILifecycleDeprecated,
			wantGroup:       "extensions",
			wantVersion:     "v1beta1",
			wantKind:        "Ingress",
			wantDeprecated:  "1.14",
			wantRemoved:     "1.22",
			wantReplacement: &APIGVK{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
			wantSourceRef:   true,
		},
		{
			name: "extensions/v1beta1 Ingress removed in 1.22",
			manifest: `apiVersion: extensions/v1beta1
kind: Ingress
metadata:
  name: legacy-ext-ingress
  namespace: web
`,
			targetVersion:   "1.22",
			wantStatus:      APILifecycleRemoved,
			wantGroup:       "extensions",
			wantVersion:     "v1beta1",
			wantKind:        "Ingress",
			wantDeprecated:  "1.14",
			wantRemoved:     "1.22",
			wantReplacement: &APIGVK{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
			wantSourceRef:   true,
		},
		{
			name: "networking.k8s.io/v1beta1 Ingress deprecated in v1.21",
			manifest: `apiVersion: networking.k8s.io/v1beta1
kind: Ingress
metadata:
  name: legacy-net-ingress
  namespace: web
`,
			targetVersion:   "v1.21",
			wantStatus:      APILifecycleDeprecated,
			wantGroup:       "networking.k8s.io",
			wantVersion:     "v1beta1",
			wantKind:        "Ingress",
			wantDeprecated:  "1.19",
			wantRemoved:     "1.22",
			wantReplacement: &APIGVK{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
			wantSourceRef:   true,
		},
		{
			name: "networking.k8s.io/v1beta1 Ingress removed in 1.22.3",
			manifest: `apiVersion: networking.k8s.io/v1beta1
kind: Ingress
metadata:
  name: legacy-net-ingress
  namespace: web
`,
			targetVersion:   "1.22.3",
			wantStatus:      APILifecycleRemoved,
			wantGroup:       "networking.k8s.io",
			wantVersion:     "v1beta1",
			wantKind:        "Ingress",
			wantDeprecated:  "1.19",
			wantRemoved:     "1.22",
			wantReplacement: &APIGVK{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
			wantSourceRef:   true,
		},
		{
			name: "networking.k8s.io/v1 Ingress is current",
			manifest: `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: current-ingress
  namespace: web
`,
			targetVersion: "1.22",
			wantStatus:    APILifecycleCurrent,
			wantGroup:     "networking.k8s.io",
			wantVersion:   "v1",
			wantKind:      "Ingress",
		},
		{
			// Pins the documented scheme-fallback limitation: scheme.Scheme
			// reflects k8s.io/api v0.34.3 and does not track API introduction
			// releases, so networking.k8s.io/v1 Ingress (introduced in 1.19)
			// reports current at pre-introduction target 1.18.
			name: "networking.k8s.io/v1 Ingress at pre-introduction target 1.18 reports current",
			manifest: `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: pre-intro-ingress
  namespace: web
`,
			targetVersion: "1.18",
			wantStatus:    APILifecycleCurrent,
			wantGroup:     "networking.k8s.io",
			wantVersion:   "v1",
			wantKind:      "Ingress",
		},
		{
			name: "custom resource with kind Ingress is unchecked",
			manifest: `apiVersion: example.com/v1
kind: Ingress
metadata:
  name: custom-ingress
  namespace: web
`,
			targetVersion: "1.22",
			wantStatus:    APILifecycleUnchecked,
			wantGroup:     "example.com",
			wantVersion:   "v1",
			wantKind:      "Ingress",
		},
		{
			name: "networking.k8s.io/v1beta1 Ingress current before deprecation in 1.18",
			manifest: `apiVersion: networking.k8s.io/v1beta1
kind: Ingress
metadata:
  name: early-net-ingress
`,
			targetVersion: "1.18",
			wantStatus:    APILifecycleCurrent,
			wantGroup:     "networking.k8s.io",
			wantVersion:   "v1beta1",
			wantKind:      "Ingress",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report, err := CheckDeprecatedAPIs([]byte(tt.manifest), tt.targetVersion)
			if err != nil {
				t.Fatalf("CheckDeprecatedAPIs() unexpected error: %v", err)
			}
			if len(report.Findings) != 1 {
				t.Fatalf("len(Findings) = %d, want 1", len(report.Findings))
			}
			got := report.Findings[0]
			if got.Status != tt.wantStatus {
				t.Errorf("Status = %q, want %q", got.Status, tt.wantStatus)
			}
			if got.Group != tt.wantGroup || got.Version != tt.wantVersion || got.Kind != tt.wantKind {
				t.Errorf("GVK = (%q, %q, %q), want (%q, %q, %q)", got.Group, got.Version, got.Kind, tt.wantGroup, tt.wantVersion, tt.wantKind)
			}
			if got.DeprecatedIn != tt.wantDeprecated {
				t.Errorf("DeprecatedIn = %q, want %q", got.DeprecatedIn, tt.wantDeprecated)
			}
			if got.RemovedIn != tt.wantRemoved {
				t.Errorf("RemovedIn = %q, want %q", got.RemovedIn, tt.wantRemoved)
			}
			if !reflect.DeepEqual(got.Replacement, tt.wantReplacement) {
				t.Errorf("Replacement = %+v, want %+v", got.Replacement, tt.wantReplacement)
			}
			if tt.wantSourceRef && got.SourceRef == "" {
				t.Error("SourceRef is empty, want non-empty URL")
			}
			if !tt.wantSourceRef && got.SourceRef != "" {
				t.Errorf("SourceRef = %q, want empty", got.SourceRef)
			}
		})
	}
}

func TestCheckDeprecatedAPIsRepresentativeEntries(t *testing.T) {
	tests := []struct {
		name            string
		apiVersion      string
		kind            string
		targetVersion   string
		wantStatus      APILifecycleStatus
		wantReplacement *APIGVK
		wantGuidance    bool
		wantDeprecated  string
		wantRemoved     string
		wantSourceRef   string
	}{
		{
			name:          "never-served apps/v1beta1 ReplicaSet is unchecked",
			apiVersion:    "apps/v1beta1",
			kind:          "ReplicaSet",
			targetVersion: "1.34",
			wantStatus:    APILifecycleUnchecked,
		},
		{
			name:            "extensions/v1beta1 ReplicaSet remains removed",
			apiVersion:      "extensions/v1beta1",
			kind:            "ReplicaSet",
			targetVersion:   "1.34",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "apps", Version: "v1", Kind: "ReplicaSet"},
			wantGuidance:    true,
		},
		{
			name:            "apps/v1beta2 ReplicaSet remains removed",
			apiVersion:      "apps/v1beta2",
			kind:            "ReplicaSet",
			targetVersion:   "1.34",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "apps", Version: "v1", Kind: "ReplicaSet"},
			wantGuidance:    true,
		},
		{
			name:            "storage.k8s.io/v1beta1 VolumeAttributesClass deprecated at target 1.34",
			apiVersion:      "storage.k8s.io/v1beta1",
			kind:            "VolumeAttributesClass",
			targetVersion:   "1.34",
			wantStatus:      APILifecycleDeprecated,
			wantReplacement: &APIGVK{Group: "storage.k8s.io", Version: "v1", Kind: "VolumeAttributesClass"},
			wantGuidance:    true,
			wantDeprecated:  "1.34",
			wantRemoved:     "1.37",
			wantSourceRef:   "https://github.com/kubernetes/api/blob/v0.34.3/storage/v1beta1/zz_generated.prerelease-lifecycle.go",
		},
		{
			name:            "storage.k8s.io/v1alpha1 VolumeAttributesClass deprecated at target 1.34",
			apiVersion:      "storage.k8s.io/v1alpha1",
			kind:            "VolumeAttributesClass",
			targetVersion:   "1.34",
			wantStatus:      APILifecycleDeprecated,
			wantReplacement: &APIGVK{Group: "storage.k8s.io", Version: "v1", Kind: "VolumeAttributesClass"},
			wantGuidance:    true,
			wantDeprecated:  "1.32",
			wantRemoved:     "1.35",
			wantSourceRef:   "https://github.com/kubernetes/api/blob/v0.34.3/storage/v1alpha1/zz_generated.prerelease-lifecycle.go",
		},
		{
			name:           "networking.k8s.io/v1beta1 IPAddress deprecated at target 1.34",
			apiVersion:     "networking.k8s.io/v1beta1",
			kind:           "IPAddress",
			targetVersion:  "1.34",
			wantStatus:     APILifecycleDeprecated,
			wantGuidance:   true,
			wantDeprecated: "1.34",
			wantRemoved:    "1.37",
			wantSourceRef:  "https://github.com/kubernetes/api/blob/v0.34.3/networking/v1beta1/zz_generated.prerelease-lifecycle.go",
		},
		{
			name:           "networking.k8s.io/v1beta1 ServiceCIDR deprecated at target 1.34",
			apiVersion:     "networking.k8s.io/v1beta1",
			kind:           "ServiceCIDR",
			targetVersion:  "1.34",
			wantStatus:     APILifecycleDeprecated,
			wantGuidance:   true,
			wantDeprecated: "1.34",
			wantRemoved:    "1.37",
			wantSourceRef:  "https://github.com/kubernetes/api/blob/v0.34.3/networking/v1beta1/zz_generated.prerelease-lifecycle.go",
		},
		{
			name:           "certificates.k8s.io/v1alpha1 ClusterTrustBundle deprecated at target 1.34",
			apiVersion:     "certificates.k8s.io/v1alpha1",
			kind:           "ClusterTrustBundle",
			targetVersion:  "1.34",
			wantStatus:     APILifecycleDeprecated,
			wantGuidance:   true,
			wantDeprecated: "1.34",
			wantRemoved:    "1.37",
			wantSourceRef:  "https://github.com/kubernetes/api/blob/v0.34.3/certificates/v1alpha1/zz_generated.prerelease-lifecycle.go",
		},
		{
			name:           "storagemigration.k8s.io/v1alpha1 StorageVersionMigration deprecated at target 1.34",
			apiVersion:     "storagemigration.k8s.io/v1alpha1",
			kind:           "StorageVersionMigration",
			targetVersion:  "1.34",
			wantStatus:     APILifecycleDeprecated,
			wantGuidance:   true,
			wantDeprecated: "1.33",
			wantRemoved:    "1.36",
			wantSourceRef:  "https://github.com/kubernetes/api/blob/v0.34.3/storagemigration/v1alpha1/zz_generated.prerelease-lifecycle.go",
		},
		{
			name:          "PodSecurityPolicy deprecated in 1.24",
			apiVersion:    "policy/v1beta1",
			kind:          "PodSecurityPolicy",
			targetVersion: "1.24",
			wantStatus:    APILifecycleDeprecated,
			wantGuidance:  true,
		},
		{
			name:          "PodSecurityPolicy removed in 1.25",
			apiVersion:    "policy/v1beta1",
			kind:          "PodSecurityPolicy",
			targetVersion: "1.25",
			wantStatus:    APILifecycleRemoved,
			wantGuidance:  true,
		},
		{
			name:            "CronJob current in 1.20",
			apiVersion:      "batch/v1beta1",
			kind:            "CronJob",
			targetVersion:   "1.20",
			wantStatus:      APILifecycleCurrent,
			wantReplacement: nil,
		},
		{
			name:            "CronJob deprecated in 1.21",
			apiVersion:      "batch/v1beta1",
			kind:            "CronJob",
			targetVersion:   "1.21",
			wantStatus:      APILifecycleDeprecated,
			wantReplacement: &APIGVK{Group: "batch", Version: "v1", Kind: "CronJob"},
			wantGuidance:    true,
		},
		{
			name:            "CronJob removed in 1.25",
			apiVersion:      "batch/v1beta1",
			kind:            "CronJob",
			targetVersion:   "1.25",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "batch", Version: "v1", Kind: "CronJob"},
			wantGuidance:    true,
		},
		{
			name:            "Deployment apps/v1beta1 removed in 1.16",
			apiVersion:      "apps/v1beta1",
			kind:            "Deployment",
			targetVersion:   "1.16",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "apps", Version: "v1", Kind: "Deployment"},
			wantGuidance:    true,
		},
		{
			name:            "HorizontalPodAutoscaler autoscaling/v2beta1 removed in 1.25",
			apiVersion:      "autoscaling/v2beta1",
			kind:            "HorizontalPodAutoscaler",
			targetVersion:   "1.25",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "autoscaling", Version: "v2", Kind: "HorizontalPodAutoscaler"},
			wantGuidance:    true,
		},
		{
			name:            "CSIDriver storage.k8s.io/v1beta1 removed in 1.22",
			apiVersion:      "storage.k8s.io/v1beta1",
			kind:            "CSIDriver",
			targetVersion:   "1.22",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "storage.k8s.io", Version: "v1", Kind: "CSIDriver"},
			wantGuidance:    true,
		},
		{
			name:            "FlowSchema v1beta3 removed in 1.32",
			apiVersion:      "flowcontrol.apiserver.k8s.io/v1beta3",
			kind:            "FlowSchema",
			targetVersion:   "1.32",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "flowcontrol.apiserver.k8s.io", Version: "v1", Kind: "FlowSchema"},
			wantGuidance:    true,
		},
		{
			name:          "core v1 Endpoints current in 1.32",
			apiVersion:    "v1",
			kind:          "Endpoints",
			targetVersion: "1.32",
			wantStatus:    APILifecycleCurrent,
		},
		{
			name:            "core v1 Endpoints deprecated in 1.33",
			apiVersion:      "v1",
			kind:            "Endpoints",
			targetVersion:   "1.33",
			wantStatus:      APILifecycleDeprecated,
			wantReplacement: &APIGVK{Group: "discovery.k8s.io", Version: "v1", Kind: "EndpointSlice"},
			wantGuidance:    true,
		},
		{
			name:            "ValidatingAdmissionPolicy v1beta1 deprecated in 1.33",
			apiVersion:      "admissionregistration.k8s.io/v1beta1",
			kind:            "ValidatingAdmissionPolicy",
			targetVersion:   "1.33",
			wantStatus:      APILifecycleDeprecated,
			wantReplacement: &APIGVK{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicy"},
			wantGuidance:    true,
		},
		{
			name:            "ValidatingAdmissionPolicy v1beta1 removed in 1.34",
			apiVersion:      "admissionregistration.k8s.io/v1beta1",
			kind:            "ValidatingAdmissionPolicy",
			targetVersion:   "1.34",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicy"},
			wantGuidance:    true,
		},
		{
			name:            "ValidatingAdmissionPolicyBinding v1beta1 removed in 1.34",
			apiVersion:      "admissionregistration.k8s.io/v1beta1",
			kind:            "ValidatingAdmissionPolicyBinding",
			targetVersion:   "1.34",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicyBinding"},
			wantGuidance:    true,
		},
		{
			name:            "SelfSubjectReview v1beta1 deprecated in 1.32",
			apiVersion:      "authentication.k8s.io/v1beta1",
			kind:            "SelfSubjectReview",
			targetVersion:   "1.32",
			wantStatus:      APILifecycleDeprecated,
			wantReplacement: &APIGVK{Group: "authentication.k8s.io", Version: "v1", Kind: "SelfSubjectReview"},
			wantGuidance:    true,
		},
		{
			name:            "SelfSubjectReview v1beta1 removed in 1.33",
			apiVersion:      "authentication.k8s.io/v1beta1",
			kind:            "SelfSubjectReview",
			targetVersion:   "1.33",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "authentication.k8s.io", Version: "v1", Kind: "SelfSubjectReview"},
			wantGuidance:    true,
		},
		{
			name:            "ValidatingAdmissionPolicy v1alpha1 removed in 1.32",
			apiVersion:      "admissionregistration.k8s.io/v1alpha1",
			kind:            "ValidatingAdmissionPolicy",
			targetVersion:   "1.32",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicy"},
			wantGuidance:    true,
		},
		{
			name:            "VolumeAttachment storage.k8s.io/v1alpha1 removed in 1.24",
			apiVersion:      "storage.k8s.io/v1alpha1",
			kind:            "VolumeAttachment",
			targetVersion:   "1.24",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "storage.k8s.io", Version: "v1", Kind: "VolumeAttachment"},
			wantGuidance:    true,
		},
		{
			name:            "ControllerRevision apps/v1beta1 removed in 1.16",
			apiVersion:      "apps/v1beta1",
			kind:            "ControllerRevision",
			targetVersion:   "1.16",
			wantStatus:      APILifecycleRemoved,
			wantReplacement: &APIGVK{Group: "apps", Version: "v1", Kind: "ControllerRevision"},
			wantGuidance:    true,
		},
		{
			name:          "core v1 ConfigMap is current in 1.34",
			apiVersion:    "v1",
			kind:          "ConfigMap",
			targetVersion: "1.34",
			wantStatus:    APILifecycleCurrent,
		},
		{
			name:          "apps/v1 Deployment is current in 1.34",
			apiVersion:    "apps/v1",
			kind:          "Deployment",
			targetVersion: "1.34",
			wantStatus:    APILifecycleCurrent,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := "apiVersion: " + tt.apiVersion + "\nkind: " + tt.kind + "\nmetadata:\n  name: sample\n"
			report, err := CheckDeprecatedAPIs([]byte(manifest), tt.targetVersion)
			if err != nil {
				t.Fatalf("CheckDeprecatedAPIs() unexpected error: %v", err)
			}
			got := report.Findings[0]
			if got.Status != tt.wantStatus {
				t.Errorf("Status = %q, want %q", got.Status, tt.wantStatus)
			}
			if !reflect.DeepEqual(got.Replacement, tt.wantReplacement) {
				t.Errorf("Replacement = %+v, want %+v", got.Replacement, tt.wantReplacement)
			}
			if tt.wantDeprecated != "" && got.DeprecatedIn != tt.wantDeprecated {
				t.Errorf("DeprecatedIn = %q, want %q", got.DeprecatedIn, tt.wantDeprecated)
			}
			if tt.wantRemoved != "" && got.RemovedIn != tt.wantRemoved {
				t.Errorf("RemovedIn = %q, want %q", got.RemovedIn, tt.wantRemoved)
			}
			if tt.wantSourceRef != "" && got.SourceRef != tt.wantSourceRef {
				t.Errorf("SourceRef = %q, want %q", got.SourceRef, tt.wantSourceRef)
			}
			if tt.wantGuidance && got.Guidance == "" {
				t.Error("Guidance is empty, want non-empty")
			}
		})
	}
}

func TestCheckDeprecatedAPIsMultiDocumentStream(t *testing.T) {
	manifest := strings.Join([]string{
		"# leading comment document",
		"---",
		"apiVersion: v1\r",
		"kind: ConfigMap\r",
		"metadata:\r",
		"  name: app-config\r",
		"  namespace: prod\r",
		"--- # second document",
		"apiVersion: extensions/v1beta1",
		"kind: Ingress",
		"metadata:",
		"  name: public-ingress",
		"  namespace: prod",
		"---",
		"# comment-only document",
		"--- {apiVersion: example.com/v1, kind: Ingress, metadata: {name: custom-ing, namespace: custom-ns}}",
	}, "\n")

	report, err := CheckDeprecatedAPIs([]byte(manifest), "v1.22.0")
	if err != nil {
		t.Fatalf("CheckDeprecatedAPIs() unexpected error: %v", err)
	}
	if report.TargetVersion != "1.22" {
		t.Errorf("TargetVersion = %q, want %q", report.TargetVersion, "1.22")
	}
	if len(report.Findings) != 3 {
		t.Fatalf("len(Findings) = %d, want 3", len(report.Findings))
	}

	want := []struct {
		docIdx    int
		apiVer    string
		group     string
		version   string
		kind      string
		name      string
		namespace string
		status    APILifecycleStatus
	}{
		{1, "v1", "", "v1", "ConfigMap", "app-config", "prod", APILifecycleCurrent},
		{2, "extensions/v1beta1", "extensions", "v1beta1", "Ingress", "public-ingress", "prod", APILifecycleRemoved},
		{3, "example.com/v1", "example.com", "v1", "Ingress", "custom-ing", "custom-ns", APILifecycleUnchecked},
	}
	for i, w := range want {
		got := report.Findings[i]
		if got.DocumentIndex != w.docIdx || got.APIVersion != w.apiVer || got.Group != w.group ||
			got.Version != w.version || got.Kind != w.kind || got.Name != w.name ||
			got.Namespace != w.namespace || got.Status != w.status {
			t.Errorf("Findings[%d] = %+v, want %+v", i, got, w)
		}
	}
}

func TestCheckDeprecatedAPIsJSONAndEmptyInput(t *testing.T) {
	jsonManifest := `{
		"apiVersion": "networking.k8s.io/v1beta1",
		"kind": "Ingress",
		"metadata": {"name": "json-ingress", "namespace": "default"}
	}`
	report, err := CheckDeprecatedAPIs([]byte(jsonManifest), "1.21")
	if err != nil {
		t.Fatalf("CheckDeprecatedAPIs(JSON) unexpected error: %v", err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Status != APILifecycleDeprecated ||
		report.Findings[0].Name != "json-ingress" || report.Findings[0].Namespace != "default" {
		t.Fatalf("unexpected JSON finding: %+v", report.Findings)
	}

	emptyReport, err := CheckDeprecatedAPIs([]byte("# only comments\n---\n\n"), "1.22")
	if err != nil {
		t.Fatalf("CheckDeprecatedAPIs(empty) unexpected error: %v", err)
	}
	if emptyReport.Findings == nil || len(emptyReport.Findings) != 0 {
		t.Fatalf("empty Findings = %#v, want non-nil empty slice", emptyReport.Findings)
	}
}

func TestCheckDeprecatedAPIsTargetVersionErrors(t *testing.T) {
	manifest := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n")
	invalidVersions := []string{
		"",
		"   ",
		"abc",
		"2.0",
		"1.15",
		"1.35",
		"1.22.0-rc.1",
		"1.22.0+build.1",
		"1",
		"1.022",
	}

	for _, ver := range invalidVersions {
		t.Run("target_"+ver, func(t *testing.T) {
			_, err := CheckDeprecatedAPIs(manifest, ver)
			if err == nil {
				t.Fatalf("CheckDeprecatedAPIs(%q) = nil, want error", ver)
			}
			if gotCode := errors.GetCode(err); gotCode != ErrInvalidTargetKubeVersionCode {
				t.Errorf("error code = %q, want %q", gotCode, ErrInvalidTargetKubeVersionCode)
			}
			if !strings.Contains(err.Error(), "1.16") || !strings.Contains(err.Error(), "1.34") {
				t.Errorf("error %q should mention supported range 1.16 to 1.34", err.Error())
			}
		})
	}
}

func TestCheckDeprecatedAPIsInvalidDocumentError(t *testing.T) {
	manifest := strings.Join([]string{
		"apiVersion: v1",
		"kind: ConfigMap",
		"metadata:",
		"  name: valid",
		"---",
		"# empty skipped doc",
		"---",
		"apiVersion: v1",
		"metadata:",
		"  name: missing-kind",
	}, "\n")

	_, err := CheckDeprecatedAPIs([]byte(manifest), "1.22")
	if err == nil {
		t.Fatal("CheckDeprecatedAPIs() = nil, want decode error")
	}
	if gotCode := errors.GetCode(err); gotCode != ErrDecodeManifestLifecycleCode {
		t.Errorf("error code = %q, want %q", gotCode, ErrDecodeManifestLifecycleCode)
	}
	if !strings.Contains(err.Error(), "document 2") {
		t.Errorf("error %q should name document 2", err.Error())
	}
}

func TestCheckDeprecatedAPIsImmutabilityAndDeterminism(t *testing.T) {
	raw := []byte("apiVersion: extensions/v1beta1\nkind: Ingress\nmetadata:\n  name: immutable-check\n  namespace: default\n")
	original := append([]byte(nil), raw...)

	first, err := CheckDeprecatedAPIs(raw, "1.22")
	if err != nil {
		t.Fatalf("first CheckDeprecatedAPIs() error: %v", err)
	}
	if !bytes.Equal(raw, original) {
		t.Fatalf("input manifest bytes were mutated")
	}

	// Mutate returned Replacement pointer to verify catalogue state cannot be corrupted.
	if first.Findings[0].Replacement == nil {
		t.Fatal("expected non-nil Replacement on first report")
	}
	first.Findings[0].Replacement.Kind = "Mutated"

	second, err := CheckDeprecatedAPIs(raw, "1.22")
	if err != nil {
		t.Fatalf("second CheckDeprecatedAPIs() error: %v", err)
	}
	if !bytes.Equal(raw, original) {
		t.Fatalf("input manifest bytes were mutated on second call")
	}
	if second.Findings[0].Replacement == nil || second.Findings[0].Replacement.Kind != "Ingress" {
		t.Fatalf("catalogue replacement leaked mutation: %+v", second.Findings[0].Replacement)
	}

	third, err := CheckDeprecatedAPIs(raw, "1.22")
	if err != nil {
		t.Fatalf("third CheckDeprecatedAPIs() error: %v", err)
	}
	b2, err := json.Marshal(second)
	if err != nil {
		t.Fatalf("marshal second report: %v", err)
	}
	b3, err := json.Marshal(third)
	if err != nil {
		t.Fatalf("marshal third report: %v", err)
	}
	if !bytes.Equal(b2, b3) {
		t.Fatalf("repeated calls produced non-deterministic output:\n%s\nvs\n%s", b2, b3)
	}
}

func TestAPILifecycleCatalogIntegrity(t *testing.T) {
	catalog, err := parseAPILifecycleCatalog(embeddedAPILifecycleCatalog)
	if err != nil {
		t.Fatalf("embedded api_lifecycle_catalog.json failed validation: %v", err)
	}
	if len(catalog.entries) == 0 {
		t.Fatal("embedded catalogue contains no entries")
	}
	if catalog.minVersion != "1.16" || catalog.maxVersion != "1.34" {
		t.Fatalf("catalog range = %s..%s, want 1.16..1.34", catalog.minVersion, catalog.maxVersion)
	}

	seen := make(map[schema.GroupVersionKind]struct{}, len(catalog.entries))
	for _, entry := range catalog.entries {
		gvk := schema.GroupVersionKind{Group: entry.Group, Version: entry.Version, Kind: entry.Kind}
		if _, dup := seen[gvk]; dup {
			t.Errorf("duplicate catalogue GVK: %s", gvk)
		}
		seen[gvk] = struct{}{}
		if !strings.HasPrefix(entry.SourceRef, "https://") {
			t.Errorf("entry %s has non-HTTPS sourceRef %q", gvk, entry.SourceRef)
		}
	}
}

func TestParseAPILifecycleCatalogRejectsInvalidData(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "duplicate GVK",
			raw: `{
				"catalogVersion": "test",
				"minVersion": "1.16",
				"maxVersion": "1.34",
				"entries": [
					{"group": "extensions", "version": "v1beta1", "kind": "Ingress", "deprecatedIn": "1.14", "removedIn": "1.22", "sourceRef": "https://example.com"},
					{"group": "extensions", "version": "v1beta1", "kind": "Ingress", "deprecatedIn": "1.14", "removedIn": "1.22", "sourceRef": "https://example.com"}
				]
			}`,
		},
		{
			name: "deprecatedIn after removedIn",
			raw: `{
				"catalogVersion": "test",
				"minVersion": "1.16",
				"maxVersion": "1.34",
				"entries": [
					{"group": "extensions", "version": "v1beta1", "kind": "Ingress", "deprecatedIn": "1.23", "removedIn": "1.22", "sourceRef": "https://example.com"}
				]
			}`,
		},
		{
			name: "missing sourceRef",
			raw: `{
				"catalogVersion": "test",
				"minVersion": "1.16",
				"maxVersion": "1.34",
				"entries": [
					{"group": "extensions", "version": "v1beta1", "kind": "Ingress", "removedIn": "1.22"}
				]
			}`,
		},
		{
			name: "malformed replacement",
			raw: `{
				"catalogVersion": "test",
				"minVersion": "1.16",
				"maxVersion": "1.34",
				"entries": [
					{"group": "extensions", "version": "v1beta1", "kind": "Ingress", "removedIn": "1.22", "replacement": {"group": "networking.k8s.io", "version": "", "kind": "Ingress"}, "sourceRef": "https://example.com"}
				]
			}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseAPILifecycleCatalog([]byte(tt.raw)); err == nil {
				t.Fatalf("parseAPILifecycleCatalog(%s) = nil, want error", tt.name)
			}
		})
	}
}

func TestParseAPILifecycleCatalogAllowsFutureLifecycleVersions(t *testing.T) {
	raw := []byte(`{
		"catalogVersion": "test-future",
		"minVersion": "1.16",
		"maxVersion": "1.34",
		"entries": [
			{
				"group": "",
				"version": "v1",
				"kind": "Endpoints",
				"deprecatedIn": "1.33",
				"removedIn": "1.36",
				"sourceRef": "https://kubernetes.io/blog/2025/04/24/endpoints-deprecation/"
			},
			{
				"group": "example.k8s.io",
				"version": "v1beta1",
				"kind": "FutureWidget",
				"deprecatedIn": "1.35",
				"removedIn": "1.37",
				"sourceRef": "https://kubernetes.io/docs/reference/using-api/deprecation-guide/"
			}
		]
	}`)

	catalog, err := parseAPILifecycleCatalog(raw)
	if err != nil {
		t.Fatalf("parseAPILifecycleCatalog() rejected future lifecycle versions: %v", err)
	}

	endpointsGVK := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Endpoints"}
	endpointsEntry, ok := catalog.index[endpointsGVK]
	if !ok {
		t.Fatalf("missing indexed entry for %s", endpointsGVK)
	}
	if got := classifyGVK(endpointsGVK, 34, endpointsEntry, true); got != APILifecycleDeprecated {
		t.Errorf("Endpoints at 1.34 with removedIn 1.36 = %q, want %q", got, APILifecycleDeprecated)
	}

	widgetGVK := schema.GroupVersionKind{Group: "example.k8s.io", Version: "v1beta1", Kind: "FutureWidget"}
	widgetEntry, ok := catalog.index[widgetGVK]
	if !ok {
		t.Fatalf("missing indexed entry for %s", widgetGVK)
	}
	if got := classifyGVK(widgetGVK, 34, widgetEntry, true); got != APILifecycleCurrent {
		t.Errorf("FutureWidget at 1.34 with deprecatedIn 1.35 = %q, want %q", got, APILifecycleCurrent)
	}
}

func TestCheckDeprecatedAPIsMissingAPIVersion(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		wantDoc  string
	}{
		{
			name:     "JSON omitting apiVersion",
			manifest: `{"kind":"ConfigMap","metadata":{"name":"cm"}}`,
			wantDoc:  "document 1",
		},
		{
			name:     "YAML omitting apiVersion in second document",
			manifest: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ok\n---\nkind: ConfigMap\nmetadata:\n  name: missing-api-version\n",
			wantDoc:  "document 2",
		},
		{
			name:     "malformed apiVersion with empty version",
			manifest: `{"apiVersion":"example.com/","kind":"Widget","metadata":{"name":"bad"}}`,
			wantDoc:  "document 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CheckDeprecatedAPIs([]byte(tt.manifest), "1.22")
			if err == nil {
				t.Fatalf("CheckDeprecatedAPIs() = nil, want ErrDecodeManifestLifecycle")
			}
			if gotCode := errors.GetCode(err); gotCode != ErrDecodeManifestLifecycleCode {
				t.Errorf("error code = %q, want %q", gotCode, ErrDecodeManifestLifecycleCode)
			}
			if !strings.Contains(err.Error(), tt.wantDoc) {
				t.Errorf("error %q should name %s", err.Error(), tt.wantDoc)
			}
		})
	}
}

func TestCheckDeprecatedAPIsListExpansion(t *testing.T) {
	manifest := strings.Join([]string{
		"apiVersion: v1",
		"kind: ConfigMap",
		"metadata:",
		"  name: before-list",
		"  namespace: default",
		"---",
		`{"apiVersion":"v1","kind":"List","items":[` +
			`{"apiVersion":"extensions/v1beta1","kind":"Ingress","metadata":{"name":"legacy","namespace":"web"}},` +
			`{"apiVersion":"example.com/v1","kind":"CustomThing","metadata":{"name":"custom","namespace":"apps"}},` +
			`{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"batch/v1beta1","kind":"CronJob","metadata":{"name":"nested-job","namespace":"ops"}}]}]}`,
		"---",
		`{"apiVersion":"v1","kind":"List","items":[]}`,
		"---",
		`{"apiVersion":"example.com/v1","kind":"CustomContainer","metadata":{"name":"not-k8s-list"},"items":[{"foo":"bar"}]}`,
	}, "\n")

	report, err := CheckDeprecatedAPIs([]byte(manifest), "1.22")
	if err != nil {
		t.Fatalf("CheckDeprecatedAPIs() unexpected error: %v", err)
	}
	if len(report.Findings) != 5 {
		t.Fatalf("len(Findings) = %d, want 5: %+v", len(report.Findings), report.Findings)
	}

	want := []struct {
		docIdx    int
		apiVer    string
		kind      string
		name      string
		namespace string
		status    APILifecycleStatus
	}{
		{1, "v1", "ConfigMap", "before-list", "default", APILifecycleCurrent},
		{2, "extensions/v1beta1", "Ingress", "legacy", "web", APILifecycleRemoved},
		{2, "example.com/v1", "CustomThing", "custom", "apps", APILifecycleUnchecked},
		{2, "batch/v1beta1", "CronJob", "nested-job", "ops", APILifecycleDeprecated},
		{4, "example.com/v1", "CustomContainer", "not-k8s-list", "", APILifecycleUnchecked},
	}
	for i, w := range want {
		got := report.Findings[i]
		if got.DocumentIndex != w.docIdx || got.APIVersion != w.apiVer || got.Kind != w.kind ||
			got.Name != w.name || got.Namespace != w.namespace || got.Status != w.status {
			t.Errorf("Findings[%d] = %+v, want %+v", i, got, w)
		}
	}

	// An invalid item inside a List returns ErrDecodeManifestLifecycle naming the containing document.
	badList := `{"apiVersion":"v1","kind":"List","items":[{"kind":"ConfigMap","metadata":{"name":"no-apiversion"}}]}`
	_, err = CheckDeprecatedAPIs([]byte(badList), "1.22")
	if err == nil {
		t.Fatal("expected error for list item missing apiVersion")
	}
	if gotCode := errors.GetCode(err); gotCode != ErrDecodeManifestLifecycleCode {
		t.Errorf("error code = %q, want %q", gotCode, ErrDecodeManifestLifecycleCode)
	}
	if !strings.Contains(err.Error(), "document 1") || !strings.Contains(err.Error(), "list item 1") {
		t.Errorf("error %q should name document 1 and list item 1", err.Error())
	}
}
