package kubernetes

import (
	"reflect"
	"strings"
	"testing"

	"github.com/meshery/meshkit/errors"
)

func TestCheckDeprecatedAPIsCommentOnlyLifecycle(t *testing.T) {
	// Upstream v0.34.3 types.go comments supply the RBAC and ComponentStatus
	// deprecations; Kubernetes PR #104248 and the 1.23 changelog supply removals.
	// PriorityClass has no dated deprecation notice, so only its removal is set.
	tests := []struct {
		apiVersion, kind, deprecated, removed string
		replacement                           *APIGVK
		transitions                           map[string]APILifecycleStatus
	}{
		{"rbac.authorization.k8s.io/v1alpha1", "Role", "1.17", "1.23", &APIGVK{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"}, map[string]APILifecycleStatus{"1.16": APILifecycleCurrent, "1.17": APILifecycleDeprecated, "1.22": APILifecycleDeprecated, "1.23": APILifecycleRemoved, "1.34": APILifecycleRemoved}},
		{"rbac.authorization.k8s.io/v1alpha1", "RoleBinding", "1.17", "1.23", &APIGVK{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"}, map[string]APILifecycleStatus{"1.16": APILifecycleCurrent, "1.17": APILifecycleDeprecated, "1.22": APILifecycleDeprecated, "1.23": APILifecycleRemoved, "1.34": APILifecycleRemoved}},
		{"rbac.authorization.k8s.io/v1alpha1", "ClusterRole", "1.17", "1.23", &APIGVK{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, map[string]APILifecycleStatus{"1.16": APILifecycleCurrent, "1.17": APILifecycleDeprecated, "1.22": APILifecycleDeprecated, "1.23": APILifecycleRemoved, "1.34": APILifecycleRemoved}},
		{"rbac.authorization.k8s.io/v1alpha1", "ClusterRoleBinding", "1.17", "1.23", &APIGVK{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, map[string]APILifecycleStatus{"1.16": APILifecycleCurrent, "1.17": APILifecycleDeprecated, "1.22": APILifecycleDeprecated, "1.23": APILifecycleRemoved, "1.34": APILifecycleRemoved}},
		{"scheduling.k8s.io/v1alpha1", "PriorityClass", "", "1.23", &APIGVK{Group: "scheduling.k8s.io", Version: "v1", Kind: "PriorityClass"}, map[string]APILifecycleStatus{"1.22": APILifecycleCurrent, "1.23": APILifecycleRemoved, "1.34": APILifecycleRemoved}},
		{"v1", "ComponentStatus", "1.19", "", nil, map[string]APILifecycleStatus{"1.18": APILifecycleCurrent, "1.19": APILifecycleDeprecated, "1.34": APILifecycleDeprecated}},
	}
	for _, tt := range tests {
		for target, status := range tt.transitions {
			t.Run(tt.apiVersion+"/"+tt.kind+"/"+target, func(t *testing.T) {
				manifest := []byte("apiVersion: " + tt.apiVersion + "\nkind: " + tt.kind + "\n")
				report, err := CheckDeprecatedAPIs(manifest, target)
				if err != nil {
					t.Fatal(err)
				}
				if len(report.Findings) != 1 {
					t.Fatalf("findings = %+v, want one", report.Findings)
				}
				got := report.Findings[0]
				if got.Status != status {
					t.Fatalf("status = %q, want %q", got.Status, status)
				}
				if status == APILifecycleCurrent {
					return
				}
				if got.DeprecatedIn != tt.deprecated || got.RemovedIn != tt.removed || !reflect.DeepEqual(got.Replacement, tt.replacement) {
					t.Errorf("lifecycle = %+v, want deprecated=%q removed=%q replacement=%+v", got, tt.deprecated, tt.removed, tt.replacement)
				}
				if got.Guidance == "" || got.SourceRef == "" {
					t.Errorf("missing migration guidance or source: %+v", got)
				}
			})
		}
	}
}

func TestCheckDeprecatedAPIsDocumentEndMarker(t *testing.T) {
	const pod = "apiVersion: v1\nkind: Pod\n"
	const ingress = "apiVersion: extensions/v1beta1\nkind: Ingress\n"
	tests := []struct {
		name, manifest string
		wantErrorDoc   string
		wantStatuses   []APILifecycleStatus
	}{
		{"hidden removed API", pod + "...\n" + ingress, "document 1", nil},
		{"hidden API after comment", pod + "... # end\n# comment\n" + ingress, "document 1", nil},
		{"hidden API with CRLF", strings.ReplaceAll(pod+"...\n"+ingress, "\n", "\r\n"), "document 1", nil},
		{"later document", pod + "---\n" + pod + "...\n" + ingress, "document 2", nil},
		{"terminal marker", pod + "...\n", "", []APILifecycleStatus{APILifecycleCurrent}},
		{"terminal comments", pod + "... # end\n# comment\n\n", "", []APILifecycleStatus{APILifecycleCurrent}},
		{"explicit next document", pod + "...\n---\n" + ingress, "", []APILifecycleStatus{APILifecycleCurrent, APILifecycleRemoved}},
		{"marker in block scalar", "apiVersion: v1\nkind: ConfigMap\ndata:\n  text: |\n    ...\n    text\n", "", []APILifecycleStatus{APILifecycleCurrent}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report, err := CheckDeprecatedAPIs([]byte(tt.manifest), "1.34")
			if tt.wantErrorDoc != "" {
				if err == nil {
					t.Fatalf("got report %+v, want decode error", report)
				}
				if report != nil || errors.GetCode(err) != ErrDecodeManifestLifecycleCode || !strings.Contains(err.Error(), tt.wantErrorDoc) {
					t.Fatalf("report=%+v error=%v, want lifecycle decode error naming %s and no partial report", report, err, tt.wantErrorDoc)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Findings) != len(tt.wantStatuses) {
				t.Fatalf("findings = %+v, want %d", report.Findings, len(tt.wantStatuses))
			}
			for i, status := range tt.wantStatuses {
				if report.Findings[i].Status != status || report.Findings[i].DocumentIndex != i+1 {
					t.Errorf("finding %d = %+v, want status %q and document %d", i, report.Findings[i], status, i+1)
				}
			}
		})
	}
}
