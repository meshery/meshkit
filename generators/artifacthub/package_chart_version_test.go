package artifacthub

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const helmIndex = `apiVersion: v1
entries:
  demo:
    - name: demo
      version: 1.2.0
      urls:
        - https://charts.example.com/demo-1.2.0.tgz
    - name: demo
      version: 1.1.0
      urls:
        - https://charts.example.com/demo-1.1.0.tgz
    - name: demo
      version: 1.0.0
      urls:
        - demo-1.0.0.tgz
  padded:
    - name: padded
      version: v2022.04.14
      urls:
        - https://charts.example.com/padded-2022.04.14.tgz
    - name: padded
      version: 2.1.002
      urls:
        - https://charts.example.com/padded-2.1.002.tgz
    - name: padded
      version: 1.4.0
      urls:
        - https://charts.example.com/padded-1.4.0.tgz
    - name: padded
      version: 1.04.0
      urls:
        - https://charts.example.com/padded-1.04.0.tgz
  empty: []
`

func serveHelmIndex(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.yaml" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(helmIndex))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestUpdatePackageDataSelectsTheRequestedChartVersion(t *testing.T) {
	repoUrl := serveHelmIndex(t)
	cases := []struct {
		name, version, want string
	}{
		{"matching entry is not the first one", "1.1.0", "https://charts.example.com/demo-1.1.0.tgz"},
		{"version with a leading v", "v1.1.0", "https://charts.example.com/demo-1.1.0.tgz"},
		{"matching entry is the first one", "1.2.0", "https://charts.example.com/demo-1.2.0.tgz"},
		{"relative URL is joined to the repository URL", "1.0.0", repoUrl + "/demo-1.0.0.tgz"},
		{"no version requested keeps the first entry", "", "https://charts.example.com/demo-1.2.0.tgz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := AhPackage{Name: "demo", RepoUrl: repoUrl, Version: tc.version}
			if err := pkg.UpdatePackageData(); err != nil {
				t.Fatalf("UpdatePackageData() returned error: %v", err)
			}
			if pkg.ChartUrl != tc.want {
				t.Errorf("ChartUrl = %q, want %q", pkg.ChartUrl, tc.want)
			}
		})
	}
}

func TestUpdatePackageDataErrorsWhenTheVersionIsMissing(t *testing.T) {
	pkg := AhPackage{Name: "demo", RepoUrl: serveHelmIndex(t), Version: "9.9.9"}
	if err := pkg.UpdatePackageData(); err == nil {
		t.Fatalf("expected an error for a version not in the index, got ChartUrl %q", pkg.ChartUrl)
	}
	if pkg.ChartUrl != "" {
		t.Errorf("ChartUrl = %q, want it left empty on error", pkg.ChartUrl)
	}
}

func TestUpdatePackageDataErrorsOnAnEmptyEntryList(t *testing.T) {
	pkg := AhPackage{Name: "empty", RepoUrl: serveHelmIndex(t)}
	if err := pkg.UpdatePackageData(); err == nil {
		t.Fatal("expected an error for a chart with no listed versions, got nil")
	}
}

func TestResolvePackagesSkipsPackagesThatFailToResolve(t *testing.T) {
	repoUrl := serveHelmIndex(t)
	pkgs := []AhPackage{
		{Name: "demo", RepoUrl: repoUrl, Version: "9.9.9"},
		{Name: "demo", RepoUrl: repoUrl, Version: "1.1.0"},
	}
	resolved, err := resolvePackages(pkgs)
	if err != nil {
		t.Fatalf("resolvePackages() returned error: %v", err)
	}
	if len(resolved) != 1 {
		t.Fatalf("resolvePackages() returned %d packages, want 1", len(resolved))
	}
	if want := "https://charts.example.com/demo-1.1.0.tgz"; resolved[0].ChartUrl != want {
		t.Errorf("ChartUrl = %q, want %q", resolved[0].ChartUrl, want)
	}
}

func TestResolvePackagesReturnsTheErrorWhenNoPackageResolves(t *testing.T) {
	repoUrl := serveHelmIndex(t)
	pkgs := []AhPackage{
		{Name: "demo", RepoUrl: repoUrl, Version: "9.9.9"},
		{Name: "empty", RepoUrl: repoUrl},
	}
	resolved, err := resolvePackages(pkgs)
	if err == nil {
		t.Fatal("resolvePackages() returned no error, want one")
	}
	if len(resolved) != 0 {
		t.Errorf("resolvePackages() returned %d packages, want 0", len(resolved))
	}
}

func TestUpdatePackageDataMatchesVersionsWithLeadingZeros(t *testing.T) {
	repoUrl := serveHelmIndex(t)
	cases := []struct {
		name, version, want string
	}{
		{"index pads the month and day", "2022.4.14", "https://charts.example.com/padded-2022.04.14.tgz"},
		{"index pads the patch number", "2.1.2", "https://charts.example.com/padded-2.1.002.tgz"},
		{"exact match wins over an earlier numeric match", "1.04.0", "https://charts.example.com/padded-1.04.0.tgz"},
		{"exact match with a leading v", "v1.4.0", "https://charts.example.com/padded-1.4.0.tgz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := AhPackage{Name: "padded", RepoUrl: repoUrl, Version: tc.version}
			if err := pkg.UpdatePackageData(); err != nil {
				t.Fatalf("UpdatePackageData() returned error: %v", err)
			}
			if pkg.ChartUrl != tc.want {
				t.Errorf("ChartUrl = %q, want %q", pkg.ChartUrl, tc.want)
			}
		})
	}
}

func TestVersionSegmentsEqual(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"2022.04.14", "2022.4.14", true},
		{"2.1.002", "2.1.2", true},
		{"1.2.0", "1.2.1", false},
		{"1.2", "1.2.0", false},
		{"1.0.0-rc.1", "1.0.0-rc.1", true},
		{"1.0.0-rc.1", "1.0.0-rc.2", false},
		{"1.2.003-rc.1", "1.2.3-rc.1", true},
		{"1.0.0+build.01", "1.0.0+build.1", false},
		{"1.0.0-rc.1", "1.0.0", false},
		{"1.0.018446744073709551616", "1.0.18446744073709551616", true},
		{"1.0.00", "1.0.0", true},
	}
	for _, tc := range cases {
		if got := versionSegmentsEqual(tc.a, tc.b); got != tc.want {
			t.Errorf("versionSegmentsEqual(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
