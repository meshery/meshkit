package utils

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadFileLeavesNothingOnPartialDownload(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte("partial")) // then the connection drops
			return
		}
		_, _ = w.Write([]byte("complete"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "chart.tgz")
	if err := DownloadFile(dest, srv.URL); err == nil {
		t.Fatal("want an error for a truncated download")
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("want an empty directory, got %v", left)
	}

	if err := DownloadFile(dest, srv.URL); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "complete" {
		t.Fatalf("want the retried content, got %q", got)
	}
}
