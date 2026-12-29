package kubernetes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/utils"
)

func guardedTestChart(t *testing.T, marker string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := map[string]string{
		"demo/Chart.yaml":     "apiVersion: v2\nname: demo\nversion: 0.1.0\n",
		"demo/crds/demo.yaml": "marker: " + marker + "\n",
	}
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGuardedHelmDownloadDoesNotReuseSharedChart(t *testing.T) {
	shared := t.TempDir()
	previous := downloadLocation
	downloadLocation = shared
	defer func() { downloadLocation = previous }()
	t.Setenv(utils.AllowedInternalHostsEnv, "127.0.0.1")
	t.Setenv(utils.DownloadMaxBytesEnv, "")
	t.Setenv(utils.DownloadTimeoutEnv, "")

	stale := guardedTestChart(t, "stale")
	if err := os.WriteFile(filepath.Join(shared, "demo.tgz"), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	first := guardedTestChart(t, "first")
	second := guardedTestChart(t, "second")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if strings.HasPrefix(r.URL.Path, "/first/") {
			_, _ = w.Write(first)
		} else {
			_, _ = w.Write(second)
		}
	}))
	defer srv.Close()

	for _, name := range []string{"first", "second"} {
		got, err := GetManifestsFromHelmPublicOnly(srv.URL + "/" + name + "/demo.tgz")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "marker: "+name) {
			t.Errorf("%s chart returned %q", name, got)
		}
	}
	t.Setenv(utils.AllowedInternalHostsEnv, "")
	if _, err := GetManifestsFromHelmPublicOnly(srv.URL + "/first/demo.tgz"); err == nil {
		t.Error("cached chart bypassed the destination guard")
	}
	if hits.Load() != 2 {
		t.Errorf("server received %d requests, want 2", hits.Load())
	}
}
