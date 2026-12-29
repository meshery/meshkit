package github

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/utils"
)

func TestURLGetContentRefusesLoopbackSource(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: widgets\n"))
	}))
	defer srv.Close()

	previous := downloadURLFile
	downloadURLFile = utils.DownloadFilePublicOnly
	defer func() { downloadURLFile = previous }()

	parsed, err := url.Parse(srv.URL + "/widget.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (URL{URL: parsed, PackageName: "widgets"}).GetContent(); err == nil {
		t.Fatal("expected a loopback source URL to be refused")
	}
	if hits.Load() != 0 {
		t.Fatalf("loopback server received %d requests, want 0", hits.Load())
	}
}
