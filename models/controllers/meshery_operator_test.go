package controllers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	mesherykube "github.com/meshery/meshkit/utils/kubernetes"
)

func TestMesheryOperatorHelmOverridesDeleteFlag(t *testing.T) {
	testCases := []struct {
		name       string
		invoke     func(IMesheryController) error
		wantDelete bool
	}{
		{
			name: "Deploy passes delete=false",
			invoke: func(c IMesheryController) error {
				return c.Deploy(false)
			},
			wantDelete: false,
		},
		{
			name: "Undeploy passes delete=true",
			invoke: func(c IMesheryController) error {
				return c.Undeploy()
			},
			wantDelete: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			helmRepo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			}))
			defer helmRepo.Close()

			var (
				gotDelete      bool
				callbackCalled bool
			)

			op := NewMesheryOperatorHandler(&mesherykube.Client{}, OperatorDeploymentConfig{
				HelmChartRepo:         helmRepo.URL,
				MesheryReleaseVersion: "0.0.1",
				GetHelmOverrides: func(delete bool) map[string]interface{} {
					callbackCalled = true
					gotDelete = delete
					return nil
				},
			})

			err := tc.invoke(op)
			if err == nil {
				t.Fatalf("expected Helm chart lookup error from 404 repo, got nil")
			}
			if !callbackCalled {
				t.Fatalf("expected GetHelmOverrides callback to be invoked")
			}
			if gotDelete != tc.wantDelete {
				t.Fatalf("GetHelmOverrides(delete) = %v, want %v", gotDelete, tc.wantDelete)
			}
		})
	}
}
