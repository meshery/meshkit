package artifacthub

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/utils"
)

func TestArtifactHubFetchesAreGuarded(t *testing.T) {
	t.Setenv(utils.AllowedInternalHostsEnv, "")
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, "")
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("entries: {}"))
	}))
	defer srv.Close()

	t.Run("repository index", func(t *testing.T) {
		pkg := AhPackage{Name: "guarded-index", RepoUrl: srv.URL}
		if err := pkg.UpdatePackageData(); err == nil {
			t.Fatal("expected a loopback repository index to be refused")
		}
	})
	t.Run("chart url", func(t *testing.T) {
		pkg := AhPackage{Name: "guarded-chart", ChartUrl: srv.URL + "/guarded-chart-0.0.1.tgz"}
		if _, err := pkg.GenerateComponents(""); err == nil {
			t.Fatal("expected a loopback chart URL to be refused")
		}
		if res := FilterPackagesWithCrds([]AhPackage{pkg}); len(res) != 0 {
			t.Fatalf("loopback chart URL was accepted by the scanner filter: %v", res)
		}
	})
	if hits.Load() != 0 {
		t.Fatalf("loopback server received %d requests, want 0", hits.Load())
	}
}
