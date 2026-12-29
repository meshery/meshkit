package utils

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/meshery/meshkit/errors"
)

func TestIsRestrictedDownloadAddr(t *testing.T) {
	restricted := []string{
		"127.0.0.1", "127.8.8.8", "::1",
		"10.0.0.1", "172.16.5.4", "192.168.1.1", "fd12:3456:789a::1",
		"169.254.169.254", "169.254.0.1", "fe80::1", "fd00:ec2::254",
		"0.0.0.0", "::", "224.0.0.1", "ff02::1",
		"100.64.0.1", "198.18.0.1", "240.0.0.1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254",
		"64:ff9b::a9fe:a9fe%eth0", "fd00:ec2::254%eth0", "2002:a00:1::1%eth0",
		"0.1.2.3", "168.63.129.16", "192.0.0.192", "192.0.2.1", "192.88.99.1",
		"198.51.100.1", "203.0.113.1",
		"64:ff9b:1::a00:1", "2002:a00:1::1", "fec0::1", "::10.0.0.1", "100::1",
		"2001::1", "2001:db8::1", "3fff::1",
	}
	for _, s := range restricted {
		if !IsRestrictedDownloadAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be restricted", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if IsRestrictedDownloadAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
	if !IsRestrictedDownloadAddr(netip.Addr{}) {
		t.Error("invalid address should be restricted")
	}
}

func TestDownloadFilePublicOnlyRefusesNonPublicDestinations(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()
	srvURL, _ := url.Parse(srv.URL)
	port := srvURL.Port()

	targets := []string{
		srv.URL + "/file.yaml",
		"http://localhost:" + port + "/file.yaml",
		"http://[::1]:" + port + "/file.yaml",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/file.yaml",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"file:///etc/hostname",
	}
	for _, target := range targets {
		dst := filepath.Join(t.TempDir(), "download")
		if err := DownloadFilePublicOnly(dst, target); err == nil {
			t.Errorf("%s: expected refusal", target)
		}
		if _, err := os.Stat(dst); err == nil {
			t.Errorf("%s: refused download left a file behind", target)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("loopback server received %d requests, want 0", hits.Load())
	}
}

func TestSafeDownloadCheckRedirect(t *testing.T) {
	mustURL := func(s string) *http.Request {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	for _, target := range []string{
		"http://127.0.0.1/x",
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.0.10/x",
		"http://[::1]/x",
		"file:///etc/hostname",
	} {
		if err := safeDownloadCheckRedirect(mustURL(target), []*http.Request{mustURL("https://example.com/")}); err == nil {
			t.Errorf("redirect to %s should be refused", target)
		}
	}
	if err := safeDownloadCheckRedirect(mustURL("https://example.com/next"), []*http.Request{mustURL("https://example.com/")}); err != nil {
		t.Errorf("redirect to a public host should pass the redirect check: %v", err)
	}
	via := make([]*http.Request, safeDownloadMaxRedirects)
	for i := range via {
		via[i] = mustURL("https://example.com/")
	}
	if err := safeDownloadCheckRedirect(mustURL("https://example.com/next"), via); err == nil {
		t.Error("expected redirect limit to be enforced")
	}
}

func TestSafeDownloadControl(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:80", "10.1.2.3:443", "169.254.169.254:80", "[::1]:80", "[fd00:ec2::254]:80", "[::ffff:192.168.1.1]:80"} {
		if err := safeDownloadControl("tcp", addr, nil); err == nil {
			t.Errorf("connect to %s should be refused", addr)
		}
	}
	for _, addr := range []string{"8.8.8.8:443", "[2606:4700:4700::1111]:443"} {
		if err := safeDownloadControl("tcp", addr, nil); err != nil {
			t.Errorf("connect to %s should be allowed: %v", addr, err)
		}
	}
}

type wrappedTransport struct{ http.RoundTripper }

func TestDownloadFilePublicOnlyReportsCodedRefusals(t *testing.T) {
	previous := http.DefaultTransport
	http.DefaultTransport = wrappedTransport{previous}
	defer func() { http.DefaultTransport = previous }()

	for _, target := range []string{
		"http://127.0.0.1/file.yaml?token=s3cret",
		"http://localhost:1/file.yaml?token=s3cret",
		"ftp://user:s3cret@example.com/file.yaml",
	} {
		err := DownloadFilePublicOnly(filepath.Join(t.TempDir(), "download"), target)
		if code := errors.GetCode(err); code != ErrRefusedDownloadCode {
			t.Errorf("%s: code = %q, want %q (%v)", target, code, ErrRefusedDownloadCode, err)
			continue
		}
		if text := err.Error() + errors.GetLDescription(err); strings.Contains(text, "s3cret") {
			t.Errorf("%s: error leaks a secret: %s", target, text)
		}
	}
}
