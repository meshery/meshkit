package utils

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meshery/meshkit/errors"
)

func clearDownloadEnv(t *testing.T) {
	t.Helper()
	t.Setenv(AllowedInternalHostsEnv, "")
	t.Setenv(DownloadTimeoutEnv, "")
	t.Setenv(DownloadMaxBytesEnv, "")
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
}

func TestBlockedDownloadRanges(t *testing.T) {
	cases := []struct {
		name string
		addr string
	}{
		{"loopback v4", "127.0.0.1"},
		{"loopback v4 other", "127.8.8.8"},
		{"loopback v6", "::1"},
		{"private 10/8", "10.0.0.1"},
		{"private 172.16/12", "172.16.5.4"},
		{"private 192.168/16", "192.168.1.1"},
		{"unique local", "fd12:3456:789a::1"},
		{"aws metadata", "169.254.169.254"},
		{"link local", "169.254.0.1"},
		{"link local v6", "fe80::1"},
		{"aws metadata v6", "fd00:ec2::254"},
		{"unspecified v4", "0.0.0.0"},
		{"unspecified v6", "::"},
		{"multicast v4", "224.0.0.1"},
		{"multicast v6", "ff02::1"},
		{"shared address space", "100.64.0.1"},
		{"alibaba metadata", "100.100.100.200"},
		{"benchmarking", "198.18.0.1"},
		{"reserved", "240.0.0.1"},
		{"broadcast", "255.255.255.255"},
		{"mapped loopback", "::ffff:127.0.0.1"},
		{"mapped private", "::ffff:10.0.0.1"},
		{"mapped metadata", "::ffff:169.254.169.254"},
		{"this network", "0.1.2.3"},
		{"azure platform", "168.63.129.16"},
		{"oracle metadata", "192.0.0.192"},
		{"ietf protocol assignments", "192.0.0.1"},
		{"documentation 192.0.2", "192.0.2.1"},
		{"6to4 relay", "192.88.99.1"},
		{"documentation 198.51.100", "198.51.100.1"},
		{"documentation 203.0.113", "203.0.113.1"},
		{"nat64 well known", "64:ff9b::a9fe:a9fe"},
		{"nat64 local use", "64:ff9b:1::a00:1"},
		{"nat64 zoned", "64:ff9b::a9fe:a9fe%eth0"},
		{"6to4", "2002:a00:1::1"},
		{"site local", "fec0::1"},
		{"ipv4 compatible", "::10.0.0.1"},
		{"discard", "100::1"},
		{"ietf v6", "2001::1"},
		{"documentation v6", "2001:db8::1"},
		{"documentation 3fff", "3fff::1"},
	}
	policy := newDownloadPolicy(nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := netip.MustParseAddr(tc.addr)
			if !IsRestrictedDownloadAddr(addr) {
				t.Errorf("%s should be restricted", tc.addr)
			}
			if policy.allowsAddr("example.com", addr) {
				t.Errorf("%s should be refused by the default policy", tc.addr)
			}
		})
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
	clearDownloadEnv(t)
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
		"http://192.0.0.192/latest/",
		"http://168.63.129.16/",
		"http://100.100.100.200/latest/meta-data/",
		"http://0.1.2.3/",
		"file:///etc/hostname",
	}
	for _, target := range targets {
		dst := filepath.Join(t.TempDir(), "download")
		err := DownloadFilePublicOnly(dst, target)
		if err == nil {
			t.Errorf("%s: expected refusal", target)
		} else if code := errors.GetCode(err); code != ErrRefusedDownloadCode {
			t.Errorf("%s: code = %q, want %q (%v)", target, code, ErrRefusedDownloadCode, err)
		}
		if _, err := os.Stat(dst); err == nil {
			t.Errorf("%s: refused download left a file behind", target)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("loopback server received %d requests, want 0", hits.Load())
	}
}

func TestAllowlistBypassesPrivateBlock(t *testing.T) {
	clearDownloadEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("internal chart"))
	}))
	defer srv.Close()
	srvURL, _ := url.Parse(srv.URL)
	port := srvURL.Port()

	cases := []struct {
		name    string
		env     string
		opts    PublicDownloadOptions
		target  string
		allowed bool
	}{
		{"no allowlist", "", PublicDownloadOptions{}, srv.URL + "/c.tgz", false},
		{"env ip", "127.0.0.1", PublicDownloadOptions{}, srv.URL + "/c.tgz", true},
		{"env cidr", "127.0.0.0/8", PublicDownloadOptions{}, srv.URL + "/c.tgz", true},
		{"env hostname", "localhost", PublicDownloadOptions{}, "http://localhost:" + port + "/c.tgz", true},
		{"env hostname does not cover ip literal", "localhost", PublicDownloadOptions{}, srv.URL + "/c.tgz", false},
		{"env list with spaces", "example.internal, 127.0.0.1", PublicDownloadOptions{}, srv.URL + "/c.tgz", true},
		{"programmatic ip", "", PublicDownloadOptions{AllowedInternalHosts: []string{"127.0.0.1"}}, srv.URL + "/c.tgz", true},
		{"programmatic hostname", "", PublicDownloadOptions{AllowedInternalHosts: []string{"LOCALHOST"}}, "http://localhost:" + port + "/c.tgz", true},
		{"unrelated entry", "10.0.0.0/8", PublicDownloadOptions{}, srv.URL + "/c.tgz", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(AllowedInternalHostsEnv, tc.env)
			dst := filepath.Join(t.TempDir(), "download")
			err := DownloadFilePublicOnlyWithOptions(dst, tc.target, tc.opts)
			if tc.allowed {
				if err != nil {
					t.Fatalf("expected allowlisted download to succeed: %v", err)
				}
				got, _ := os.ReadFile(dst)
				if string(got) != "internal chart" {
					t.Fatalf("content = %q", got)
				}
				return
			}
			if err == nil {
				t.Fatal("expected refusal")
			}
		})
	}

	t.Run("read remote file", func(t *testing.T) {
		t.Setenv(AllowedInternalHostsEnv, "127.0.0.1")
		got, err := ReadRemoteFilePublicOnly(srv.URL + "/index.yaml")
		if err != nil || got != "internal chart" {
			t.Fatalf("got %q, err %v", got, err)
		}
	})
}

func TestMetadataStaysBlockedUnderBroadAllowlist(t *testing.T) {
	broad := []string{"0.0.0.0/0", "::/0", "0.0.0.0/0,::/0,localhost,metadata", "64:ff9b::/96,64:ff9b:1::/48,2002::/16"}
	broadPrivate := map[string]string{"0.0.0.0/0": "10.0.0.1", "::/0": "fd12::1", "0.0.0.0/0,::/0,localhost,metadata": "10.0.0.1", "64:ff9b::/96,64:ff9b:1::/48,2002::/16": "64:ff9b::a00:1"}
	metadata := []string{"169.254.169.254", "fd00:ec2::254", "192.0.0.192", "168.63.129.16", "100.100.100.200", "::ffff:169.254.169.254",
		"64:ff9b::a9fe:a9fe",         // NAT64 well-known
		"64:ff9b::6464:64c8",         // NAT64 well-known, Alibaba
		"64:ff9b:1:a9fe:a9:fe00::",   // NAT64 local-use, /48 layout
		"64:ff9b:1:a9:fe:a9fe::",     // NAT64 local-use, /56 layout
		"64:ff9b:1:0:a9:fea9:fe00:0", // NAT64 local-use, /64 layout
		"64:ff9b:1::a9fe:a9fe",       // NAT64 local-use, /96 layout
		"2002:a9fe:a9fe::1",          // 6to4
		"169.254.170.2", "169.254.170.23", "fd00:ec2::23", "fd20:ce::254",
		"fd00:c1::a9fe:a9fe", "169.254.0.23", "169.254.42.42", "fd00:42::42",
		"fd00:a9fe:a9fe::1",
	}
	for _, list := range broad {
		p := newDownloadPolicy(strings.Split(list, ","))
		for _, m := range metadata {
			if p.allowsAddr("metadata", netip.MustParseAddr(m)) {
				t.Errorf("allowlist %q allowed metadata address %s", list, m)
			}
		}
		// The same broad list does allow ordinary private addresses.
		if !p.allowsAddr("internal", netip.MustParseAddr(broadPrivate[list])) {
			t.Errorf("allowlist %q should allow %s", list, broadPrivate[list])
		}
	}

	// A hostname entry that resolves to metadata does not unlock it.
	p := newDownloadPolicy([]string{"metadata.google.internal"})
	if p.allowsAddr("metadata.google.internal", netip.MustParseAddr("169.254.169.254")) {
		t.Error("hostname entry allowed a metadata address")
	}
	if !p.allowsAddr("metadata.google.internal", netip.MustParseAddr("10.0.0.1")) {
		t.Error("hostname entry should allow a private address")
	}

	// Listing a metadata address itself does not unlock it either.
	for _, entry := range []string{"169.254.169.254", "169.254.169.254/32"} {
		p := newDownloadPolicy([]string{entry})
		if p.allowsAddr("x", netip.MustParseAddr("169.254.169.254")) {
			t.Errorf("explicit entry %q allowed metadata address 169.254.169.254", entry)
		}
		if p.allowsAddr("x", netip.MustParseAddr("192.0.0.192")) {
			t.Errorf("entry %q should not allow a different metadata address", entry)
		}
	}
	p = newDownloadPolicy([]string{"169.254.0.0/16"})
	if p.allowsAddr("x", netip.MustParseAddr("169.254.169.254")) {
		t.Error("a range containing metadata is not an explicit listing")
	}
	if !p.allowsAddr("x", netip.MustParseAddr("169.254.1.1")) {
		t.Error("a range should allow other link-local addresses")
	}

	clearDownloadEnv(t)
	t.Setenv(AllowedInternalHostsEnv, "0.0.0.0/0,::/0")
	for _, target := range []string{"http://169.254.169.254/latest/meta-data/", "http://[fd00:ec2::254]/", "http://192.0.0.192/", "http://168.63.129.16/", "http://100.100.100.200/", "http://[64:ff9b::a9fe:a9fe]/latest/meta-data/", "http://[2002:a9fe:a9fe::1]/"} {
		err := DownloadFilePublicOnly(filepath.Join(t.TempDir(), "d"), target)
		if code := errors.GetCode(err); code != ErrRefusedDownloadCode {
			t.Errorf("%s: code = %q, want refusal (%v)", target, code, err)
		}
	}
}

func TestRedirectToPrivateAddressRefused(t *testing.T) {
	clearDownloadEnv(t)
	var privateHits atomic.Int32
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		privateHits.Add(1)
	}))
	defer private.Close()
	privateURL, _ := url.Parse(private.URL)

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-private":
			http.Redirect(w, r, "http://10.0.0.1/secret", http.StatusFound)
		case "/to-metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/to-ipv6-loopback":
			http.Redirect(w, r, "http://[::1]:"+privateURL.Port()+"/secret", http.StatusFound)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer redirector.Close()

	// The redirecting server itself is allowlisted; the redirect targets are not.
	t.Setenv(AllowedInternalHostsEnv, "127.0.0.1")
	for _, path := range []string{"/to-private", "/to-metadata", "/to-ipv6-loopback"} {
		dst := filepath.Join(t.TempDir(), "d")
		err := DownloadFilePublicOnly(dst, redirector.URL+path)
		if code := errors.GetCode(err); code != ErrRefusedDownloadCode {
			t.Errorf("%s: code = %q, want refusal (%v)", path, code, err)
		}
	}
	if privateHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests", privateHits.Load())
	}

	dst := filepath.Join(t.TempDir(), "d")
	if err := DownloadFilePublicOnly(dst, redirector.URL+"/ok"); err != nil {
		t.Fatalf("allowlisted source should download: %v", err)
	}

	p := newDownloadPolicy(nil)
	for _, target := range []string{"http://127.0.0.1/x", "http://192.168.0.10/x", "http://[::1]/x", "file:///etc/hostname"} {
		u, _ := url.Parse(target)
		if err := p.checkRedirect(&http.Request{URL: u}, []*http.Request{{URL: u}}); err == nil {
			t.Errorf("redirect to %s should be refused", target)
		}
	}
	via := make([]*http.Request, safeDownloadMaxRedirects)
	u, _ := url.Parse("https://example.com/")
	for i := range via {
		via[i] = &http.Request{URL: u}
	}
	if err := p.checkRedirect(&http.Request{URL: u}, via); err == nil {
		t.Error("expected redirect limit to be enforced")
	}
}

const proxyChildEnv = "MESHKIT_SAFE_DOWNLOAD_PROXY_TEST_CHILD"

// TestProxyFromEnvironmentIsUsed runs in a child process, because
// http.ProxyFromEnvironment reads the proxy environment once per process and
// other tests in this package may already have used it.
func TestProxyFromEnvironmentIsUsed(t *testing.T) {
	if os.Getenv(proxyChildEnv) == "1" {
		proxyChildChecks(t)
		return
	}
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestProxyFromEnvironmentIsUsed$", "-test.v")
	cmd.Env = append(os.Environ(), DownloadTimeoutEnv+"=", DownloadMaxBytesEnv+"=", "REQUEST_METHOD=", proxyChildEnv+"=1", "HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=", AllowedInternalHostsEnv+"=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child test failed: %v\n%s", err, out)
	}
	if proxied.Load() == 0 {
		t.Fatalf("proxy was never used\n%s", out)
	}
}

func proxyChildChecks(t *testing.T) {
	previous := lookupDownloadHost
	lookupDownloadHost = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "packages.example.com":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "internal.example.com":
			return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
		case "metadata.example.com":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	defer func() { lookupDownloadHost = previous }()

	dst := filepath.Join(t.TempDir(), "d")
	if err := DownloadFilePublicOnly(dst, "http://packages.example.com/chart.tgz"); err != nil {
		t.Fatalf("download through proxy failed: %v", err)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "via proxy" {
		t.Fatalf("content = %q, want the proxy response", got)
	}

	for _, target := range []string{"http://internal.example.com/chart.tgz", "http://metadata.example.com/", "http://10.0.0.9/chart.tgz"} {
		err := DownloadFilePublicOnly(filepath.Join(t.TempDir(), "d"), target)
		if code := errors.GetCode(err); code != ErrRefusedDownloadCode {
			t.Errorf("%s: code = %q, want refusal (%v)", target, code, err)
		}
	}

	t.Setenv(AllowedInternalHostsEnv, "internal.example.com")
	if err := DownloadFilePublicOnly(filepath.Join(t.TempDir(), "d"), "http://internal.example.com/chart.tgz"); err != nil {
		t.Fatalf("allowlisted internal host through proxy failed: %v", err)
	}
	t.Setenv(AllowedInternalHostsEnv, "0.0.0.0/0")
	if err := DownloadFilePublicOnly(filepath.Join(t.TempDir(), "d"), "http://metadata.example.com/"); err == nil {
		t.Fatal("metadata through proxy should stay blocked under a broad allowlist")
	}
}

func TestDownloadTimeoutOption(t *testing.T) {
	clearDownloadEnv(t)
	if d, err := downloadTimeout(PublicDownloadOptions{}); err != nil || d != 5*time.Minute {
		t.Fatalf("default timeout = %v, %v", d, err)
	}
	t.Setenv(DownloadTimeoutEnv, "90s")
	if d, err := downloadTimeout(PublicDownloadOptions{}); err != nil || d != 90*time.Second {
		t.Fatalf("env timeout = %v, %v", d, err)
	}
	if d, err := downloadTimeout(PublicDownloadOptions{Timeout: time.Second}); err != nil || d != time.Second {
		t.Fatalf("option timeout = %v, %v", d, err)
	}
	t.Setenv(DownloadTimeoutEnv, "soon")
	if _, err := downloadTimeout(PublicDownloadOptions{}); err == nil {
		t.Fatal("invalid timeout env should fail")
	}

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)
	t.Setenv(AllowedInternalHostsEnv, "127.0.0.1")
	t.Setenv(DownloadTimeoutEnv, "")
	start := time.Now()
	err := DownloadFilePublicOnlyWithOptions(filepath.Join(t.TempDir(), "d"), srv.URL, PublicDownloadOptions{Timeout: 200 * time.Millisecond})
	if err == nil {
		t.Fatal("expected timeout")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("timeout option not honored, took %v", time.Since(start))
	}
}

func TestSafeDownloadControl(t *testing.T) {
	p := newDownloadPolicy(nil)
	for _, addr := range []string{"127.0.0.1:80", "10.1.2.3:443", "169.254.169.254:80", "[::1]:80", "[fd00:ec2::254]:80", "[::ffff:192.168.1.1]:80"} {
		if err := p.checkDialed(addr, ""); err == nil {
			t.Errorf("connect to %s should be refused", addr)
		}
	}
	for _, addr := range []string{"8.8.8.8:443", "[2606:4700:4700::1111]:443"} {
		if err := p.checkDialed(addr, ""); err != nil {
			t.Errorf("connect to %s should be allowed: %v", addr, err)
		}
	}
}

type wrappedTransport struct{ http.RoundTripper }

func TestDownloadFilePublicOnlyReportsCodedRefusals(t *testing.T) {
	clearDownloadEnv(t)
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
