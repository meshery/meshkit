package utils

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshery/meshkit/errors"
)

func TestGuardedDownloadSizeLimit(t *testing.T) {
	clearDownloadEnv(t)
	t.Setenv(AllowedInternalHostsEnv, "127.0.0.1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := "12345"
		if r.URL.Path == "/large" || r.URL.Path == "/chunked" {
			body = "123456"
		}
		if r.URL.Path == "/chunked" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
		}
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	cases := []struct {
		name    string
		path    string
		env     string
		opt     int64
		wantErr bool
	}{
		{"default", "/exact", "", 0, false},
		{"exact environment limit", "/exact", "5", 0, false},
		{"environment limit exceeded", "/large", "5", 0, true},
		{"chunked limit exceeded", "/chunked", "5", 0, true},
		{"option exceeds limit", "/large", "", 5, true},
		{"option takes precedence", "/large", "2", 6, false},
		{"invalid environment", "/exact", "abc", 0, true},
		{"zero environment", "/exact", "0", 0, true},
		{"overflow environment", "/exact", "9223372036854775807", 0, true},
		{"negative option", "/exact", "", -1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(DownloadMaxBytesEnv, tc.env)
			opts := PublicDownloadOptions{MaxBytes: tc.opt}
			dst := filepath.Join(t.TempDir(), "download")
			err := DownloadFilePublicOnlyWithOptions(dst, srv.URL+tc.path, opts)
			got, readErr := ReadRemoteFilePublicOnlyWithOptions(srv.URL+tc.path, opts)
			if tc.wantErr {
				for _, e := range []error{err, readErr} {
					if code := errors.GetCode(e); code != ErrDownloadFileCode {
						t.Errorf("code = %q, want %q (%v)", code, ErrDownloadFileCode, e)
					}
				}
				if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
					t.Errorf("failed download left a file behind: %v", statErr)
				}
				return
			}
			want := "12345"
			if tc.path != "/exact" {
				want = "123456"
			}
			if err != nil || readErr != nil {
				t.Fatalf("download error = %v, read error = %v", err, readErr)
			}
			data, _ := os.ReadFile(dst)
			if string(data) != want || got != want {
				t.Errorf("download = %q, read = %q, want %q", data, got, want)
			}
		})
	}
}

func TestExplicitAllowlistCannotReachMetadata(t *testing.T) {
	clearDownloadEnv(t)
	previous := lookupDownloadHost
	lookupDownloadHost = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "metadata.test" {
			return []netip.Addr{netip.MustParseAddr("64:ff9b::a9fe:a9fe")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	defer func() { lookupDownloadHost = previous }()

	for _, target := range []string{"169.254.169.254", "64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "fd00:ec2::254", "fe80::a9fe:a9fe"} {
		addr := netip.MustParseAddr(target)
		t.Setenv(AllowedInternalHostsEnv, target+",metadata.test")
		host := target
		if strings.Contains(target, ":") {
			host = "[" + target + "]"
		}
		p := newDownloadPolicy([]string{target, "metadata.test"})
		if p.allowsAddr(target, addr) {
			t.Errorf("%s allowed by explicit entry", target)
		}
		dst := filepath.Join(t.TempDir(), "download")
		err := DownloadFilePublicOnlyWithOptions(dst, "http://"+host+"/", PublicDownloadOptions{AllowedInternalHosts: []string{target}})
		if code := errors.GetCode(err); code != ErrRefusedDownloadCode {
			t.Errorf("%s: code = %q, want refusal (%v)", target, code, err)
		}
		if _, err := ReadRemoteFilePublicOnly("http://metadata.test/"); errors.GetCode(err) != ErrRefusedDownloadCode {
			t.Errorf("hostname resolving to metadata was not refused: %v", err)
		}
	}
}

func TestDefaultGuardedDownloadSizeLimit(t *testing.T) {
	clearDownloadEnv(t)
	n, err := downloadMaxBytes(PublicDownloadOptions{})
	if err != nil || n != 100<<20 {
		t.Fatalf("default size limit = %d, err = %v", n, err)
	}
}
