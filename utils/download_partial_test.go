package utils

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadFileLeavesNothingOnPartialDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("partial")) // then the connection drops
	}))
	defer srv.Close()

	dir := t.TempDir()
	if err := DownloadFile(filepath.Join(dir, "chart.tgz"), srv.URL); err == nil {
		t.Fatal("want an error for a truncated download")
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("want an empty directory, got %v", left)
	}
}
