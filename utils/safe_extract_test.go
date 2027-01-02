package utils

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mesherrors "github.com/meshery/meshkit/errors"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func TestSafeJoin(t *testing.T) {
	dest := filepath.Join(string(filepath.Separator), "srv", "extract")
	tests := []struct {
		name    string
		entry   string
		want    string
		wantErr bool
	}{
		{name: "plain", entry: "a.txt", want: filepath.Join(dest, "a.txt")},
		{name: "nested", entry: "dir/sub/a.txt", want: filepath.Join(dest, "dir", "sub", "a.txt")},
		{name: "dot slash", entry: "./dir/a.txt", want: filepath.Join(dest, "dir", "a.txt")},
		{name: "dot", entry: ".", want: dest},
		{name: "trailing slash dir", entry: "dir/", want: filepath.Join(dest, "dir")},
		{name: "dotdot inside name", entry: "a..b/..c", want: filepath.Join(dest, "a..b", "..c")},
		{name: "parent", entry: "../evil", wantErr: true},
		{name: "parent backslash", entry: "..\\evil", wantErr: true},
		{name: "nested traversal", entry: "a/b/../../../evil", wantErr: true},
		{name: "nested backslash traversal", entry: "a\\..\\..\\evil", wantErr: true},
		{name: "mixed separators", entry: "a/..\\evil", wantErr: true},
		{name: "absolute", entry: "/etc/passwd", wantErr: true},
		{name: "absolute backslash", entry: "\\Windows\\evil", wantErr: true},
		{name: "drive letter", entry: "C:\\evil", wantErr: true},
		{name: "drive relative", entry: "c:evil", wantErr: true},
		{name: "unc", entry: "\\\\server\\share\\evil", wantErr: true},
		{name: "empty", entry: "", wantErr: true},
		{name: "nul", entry: "a\x00b", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SafeJoin(dest, tt.entry)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("SafeJoin(%q) = %q, want error", tt.entry, got)
				}
				if code := mesherrors.GetCode(err); code != ErrUnsafeArchivePathCode {
					t.Errorf("error code = %q, want %q", code, ErrUnsafeArchivePathCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("SafeJoin(%q) error = %v", tt.entry, err)
			}
			if got != tt.want {
				t.Errorf("SafeJoin(%q) = %q, want %q", tt.entry, got, tt.want)
			}
		})
	}
}

type tarSpec struct {
	name     string
	body     string
	typeflag byte
	linkname string
	mode     int64
}

func buildTarGz(t *testing.T, entries []tarSpec) string {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Mode: mode, Typeflag: tf, Linkname: e.linkname}
		if tf == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []interface{ Close() error }{tw, gw} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type zipSpec struct {
	name string
	body string
	mode os.FileMode
}

func buildZip(t *testing.T, entries []zipSpec) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "a.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// outsideFixture returns a destination dir and a sibling "outside" dir.
func outsideFixture(t *testing.T) (dest, outside string) {
	t.Helper()
	base := t.TempDir()
	dest = filepath.Join(base, "dest")
	outside = filepath.Join(base, "outside")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	return dest, outside
}

func assertOutsideEmpty(t *testing.T, outside string) {
	t.Helper()
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("files written outside destination: %s", strings.Join(names, ", "))
	}
}

func TestExtractRejectsEscapingEntries(t *testing.T) {
	names := []string{
		"../outside/evil.txt",
		"..\\outside\\evil.txt",
		"a/../../outside/evil.txt",
		"a\\..\\..\\outside\\evil.txt",
		"/outside/evil.txt",
	}
	for _, name := range names {
		t.Run("tar "+name, func(t *testing.T) {
			dest, outside := outsideFixture(t)
			archive := buildTarGz(t, []tarSpec{{name: "ok.txt", body: "ok"}, {name: name, body: "evil"}})
			err := ExtractTarGz(dest, archive)
			if err == nil {
				t.Fatalf("ExtractTarGz accepted entry %q", name)
			}
			assertArchiveErrorCode(t, err, dest, ErrUnsafeArchivePathCode)
			if _, statErr := os.Stat(filepath.Join(outside, "evil.txt")); statErr == nil {
				t.Fatalf("entry %q was written outside destination", name)
			}
			_ = outside
		})
		t.Run("zip "+name, func(t *testing.T) {
			dest, outside := outsideFixture(t)
			archive := buildZip(t, []zipSpec{{name: "ok.txt", body: "ok"}, {name: name, body: "evil"}})
			err := ExtractZip(dest, archive)
			if err == nil {
				t.Fatalf("ExtractZip accepted entry %q", name)
			}
			assertArchiveErrorCode(t, err, dest, ErrUnsafeArchivePathCode)
			if _, statErr := os.Stat(filepath.Join(outside, "evil.txt")); statErr == nil {
				t.Fatalf("entry %q was written outside destination", name)
			}
		})
	}

	t.Run("absolute path to outside dir", func(t *testing.T) {
		dest, outside := outsideFixture(t)
		archive := buildTarGz(t, []tarSpec{{name: filepath.Join(outside, "abs.txt"), body: "evil"}})
		if err := ExtractTarGz(dest, archive); err == nil {
			t.Fatal("ExtractTarGz accepted an absolute entry name")
		}
		assertOutsideEmpty(t, outside)
		z := buildZip(t, []zipSpec{{name: filepath.ToSlash(filepath.Join(outside, "abs.txt")), body: "evil"}})
		if err := ExtractZip(dest, z); err == nil {
			t.Fatal("ExtractZip accepted an absolute entry name")
		}
		assertOutsideEmpty(t, outside)
	})
}

func TestExtractRejectsLinksAndSpecialFiles(t *testing.T) {
	t.Run("tar symlink escape", func(t *testing.T) {
		dest, outside := outsideFixture(t)
		archive := buildTarGz(t, []tarSpec{{name: "link", typeflag: tar.TypeSymlink, linkname: outside}})
		if err := ExtractTarGz(dest, archive); err == nil {
			t.Fatal("symlink entry was accepted")
		}
		if _, err := os.Lstat(filepath.Join(dest, "link")); err == nil {
			t.Fatal("symlink entry was created")
		}
	})
	t.Run("tar symlink then file through link", func(t *testing.T) {
		dest, outside := outsideFixture(t)
		archive := buildTarGz(t, []tarSpec{
			{name: "link", typeflag: tar.TypeSymlink, linkname: outside},
			{name: "link/pwned.txt", body: "evil"},
		})
		if err := ExtractTarGz(dest, archive); err == nil {
			t.Fatal("symlink escape was accepted")
		}
		assertOutsideEmpty(t, outside)
	})
	t.Run("tar hardlink escape", func(t *testing.T) {
		dest, outside := outsideFixture(t)
		secret := filepath.Join(outside, "secret.txt")
		if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		archive := buildTarGz(t, []tarSpec{{name: "hard", typeflag: tar.TypeLink, linkname: secret}})
		if err := ExtractTarGz(dest, archive); err == nil {
			t.Fatal("hardlink entry was accepted")
		}
		if _, err := os.Lstat(filepath.Join(dest, "hard")); err == nil {
			t.Fatal("hardlink entry was created")
		}
	})
	t.Run("tar fifo", func(t *testing.T) {
		dest, _ := outsideFixture(t)
		f, err := os.Open(buildTarGz(t, []tarSpec{{name: "fifo", typeflag: tar.TypeFifo}}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		err = ExtractTarStream(dest, f, true, DefaultExtractLimits())
		if code := mesherrors.GetCode(err); code != ErrUnsafeArchiveEntryCode {
			t.Fatalf("fifo entry: code = %q, err = %v", code, err)
		}
	})
	t.Run("tar char device", func(t *testing.T) {
		dest, _ := outsideFixture(t)
		f, err := os.Open(buildTarGz(t, []tarSpec{{name: "dev", typeflag: tar.TypeChar}}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		err = ExtractTarStream(dest, f, true, DefaultExtractLimits())
		if code := mesherrors.GetCode(err); code != ErrUnsafeArchiveEntryCode {
			t.Fatalf("device entry: code = %q, err = %v", code, err)
		}
	})
	t.Run("zip symlink escape", func(t *testing.T) {
		dest, outside := outsideFixture(t)
		archive := buildZip(t, []zipSpec{{name: "link", body: outside, mode: os.ModeSymlink | 0o777}})
		if err := ExtractZip(dest, archive); err == nil {
			t.Fatal("zip symlink entry was accepted")
		}
		if info, err := os.Lstat(filepath.Join(dest, "link")); err == nil && info.Mode()&os.ModeSymlink != 0 {
			t.Fatal("zip symlink entry was created")
		}
	})
	t.Run("zip symlink then file through link", func(t *testing.T) {
		dest, outside := outsideFixture(t)
		archive := buildZip(t, []zipSpec{
			{name: "link", body: outside, mode: os.ModeSymlink | 0o777},
			{name: "link/pwned.txt", body: "evil"},
		})
		if err := ExtractZip(dest, archive); err == nil {
			t.Fatal("zip symlink escape was accepted")
		}
		assertOutsideEmpty(t, outside)
	})
}

func TestExtractDoesNotFollowPreexistingSymlink(t *testing.T) {
	for _, kind := range []string{"tar", "zip"} {
		t.Run(kind+" parent symlink", func(t *testing.T) {
			dest, outside := outsideFixture(t)
			if err := os.Symlink(outside, filepath.Join(dest, "link")); err != nil {
				t.Skip("symlinks unavailable")
			}
			var err error
			if kind == "tar" {
				err = ExtractTarGz(dest, buildTarGz(t, []tarSpec{{name: "link/pwned.txt", body: "evil"}}))
			} else {
				err = ExtractZip(dest, buildZip(t, []zipSpec{{name: "link/pwned.txt", body: "evil"}}))
			}
			if err == nil {
				t.Fatal("write through a pre-existing symlink was accepted")
			}
			assertOutsideEmpty(t, outside)
		})
		t.Run(kind+" target symlink", func(t *testing.T) {
			dest, outside := outsideFixture(t)
			victim := filepath.Join(outside, "victim.txt")
			if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, filepath.Join(dest, "file.txt")); err != nil {
				t.Skip("symlinks unavailable")
			}
			if kind == "tar" {
				_ = ExtractTarGz(dest, buildTarGz(t, []tarSpec{{name: "file.txt", body: "evil"}}))
			} else {
				_ = ExtractZip(dest, buildZip(t, []zipSpec{{name: "file.txt", body: "evil"}}))
			}
			got, err := os.ReadFile(victim)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "original" {
				t.Fatalf("file outside destination was overwritten through a symlink: %q", got)
			}
		})
	}
}

func TestExtractRejectsSymlinkedDestination(t *testing.T) {
	for _, kind := range []string{"tar", "zip"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			outside := filepath.Join(base, "outside")
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(base, "dest")
			if err := os.Symlink(outside, dest); err != nil {
				t.Skip("symlinks unavailable")
			}
			var err error
			if kind == "tar" {
				err = ExtractTarGz(dest, buildTarGz(t, []tarSpec{{name: "pwned.txt", body: "evil"}}))
			} else {
				err = ExtractZip(dest, buildZip(t, []zipSpec{{name: "pwned.txt", body: "evil"}}))
			}
			if err == nil {
				t.Fatal("extraction into a symlinked destination was accepted")
			}
			if code := mesherrors.GetCode(err); code != ErrUnsafeArchiveEntryCode {
				t.Fatalf("error code = %q, want %q (err: %v)", code, ErrUnsafeArchiveEntryCode, err)
			}
			assertOutsideEmpty(t, outside)
		})
	}
}

func TestExtractLimits(t *testing.T) {
	big := strings.Repeat("x", 4096)
	t.Run("per-file tar", func(t *testing.T) {
		dest, _ := outsideFixture(t)
		err := ExtractTarGzWithLimits(dest, buildTarGz(t, []tarSpec{{name: "big", body: big}}), ExtractLimits{MaxFileSize: 1024})
		if err == nil || mesherrors.GetCode(err) != ErrArchiveLimitExceededCode || !strings.Contains(err.Error(), "per-file") {
			t.Fatalf("oversized tar entry: err = %v", err)
		}
	})
	t.Run("per-file zip", func(t *testing.T) {
		dest, _ := outsideFixture(t)
		err := ExtractZipWithLimits(dest, buildZip(t, []zipSpec{{name: "big", body: big}}), ExtractLimits{MaxFileSize: 1024})
		if err == nil || !strings.Contains(err.Error(), "per-file") {
			t.Fatalf("oversized zip entry: err = %v", err)
		}
	})
	t.Run("total", func(t *testing.T) {
		dest, _ := outsideFixture(t)
		entries := []tarSpec{{name: "a", body: big}, {name: "b", body: big}, {name: "c", body: big}}
		err := ExtractTarGzWithLimits(dest, buildTarGz(t, entries), ExtractLimits{MaxTotalSize: 9000})
		if err == nil || !strings.Contains(err.Error(), "total") {
			t.Fatalf("total limit: err = %v", err)
		}
	})
	t.Run("entry count", func(t *testing.T) {
		dest, _ := outsideFixture(t)
		entries := []zipSpec{{name: "a"}, {name: "b"}, {name: "c"}}
		err := ExtractZipWithLimits(dest, buildZip(t, entries), ExtractLimits{MaxEntries: 2})
		if err == nil || !strings.Contains(err.Error(), "entries") {
			t.Fatalf("entry count limit: err = %v", err)
		}
		dest2, _ := outsideFixture(t)
		err = ExtractTarGzWithLimits(dest2, buildTarGz(t, []tarSpec{{name: "a"}, {name: "b"}, {name: "c"}}), ExtractLimits{MaxEntries: 2})
		if err == nil || !strings.Contains(err.Error(), "entries") {
			t.Fatalf("tar entry count limit: err = %v", err)
		}
	})
}

func TestExtractNormalArchive(t *testing.T) {
	dest, _ := outsideFixture(t)
	archive := buildTarGz(t, []tarSpec{
		{name: "chart/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "chart/Chart.yaml", body: "name: x\n"},
		{name: "chart/templates/deploy.yaml", body: "kind: Deployment\n"},
	})
	if err := ExtractTarGz(dest, archive); err != nil {
		t.Fatalf("ExtractTarGz() error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "chart", "templates", "deploy.yaml"))
	if err != nil || string(got) != "kind: Deployment\n" {
		t.Fatalf("tar content = %q, err = %v", got, err)
	}

	dest2, _ := outsideFixture(t)
	z := buildZip(t, []zipSpec{{name: "chart/", mode: os.ModeDir | 0o755}, {name: "chart/Chart.yaml", body: "name: x\n"}})
	if err := ExtractZip(dest2, z); err != nil {
		t.Fatalf("ExtractZip() error = %v", err)
	}
	got, err = os.ReadFile(filepath.Join(dest2, "chart", "Chart.yaml"))
	if err != nil || string(got) != "name: x\n" {
		t.Fatalf("zip content = %q, err = %v", got, err)
	}
}

func TestExtractStripsSetuidBits(t *testing.T) {
	dest, _ := outsideFixture(t)
	archive := buildTarGz(t, []tarSpec{{name: "suid", body: "x", mode: 0o4755}})
	if err := ExtractTarGz(dest, archive); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dest, "suid"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		t.Fatalf("mode = %v, want setuid/setgid/sticky bits stripped", info.Mode())
	}
}

func TestExtractTarStreamSkipLinks(t *testing.T) {
	dest, outside := outsideFixture(t)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: outside})
	_ = tw.WriteHeader(&tar.Header{Name: "ok.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
	_, _ = tw.Write([]byte("ok"))
	_ = tw.Close()
	_ = gw.Close()
	if err := ExtractTarStreamSkipLinks(dest, &buf, true, DefaultExtractLimits()); err != nil {
		t.Fatalf("skip links: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "link")); err == nil {
		t.Fatal("symlink was created")
	}
	if _, err := os.Stat(filepath.Join(dest, "ok.txt")); err != nil {
		t.Fatalf("regular file after skipped symlink missing: %v", err)
	}
}

func TestExtractTarSkipsGlobalHeader(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "0123abc"}}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "ok.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	dest, _ := outsideFixture(t)
	if err := ExtractTarStream(dest, &buf, false, DefaultExtractLimits()); err != nil {
		t.Fatalf("ExtractTarStream() error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "pax_global_header")); !os.IsNotExist(err) {
		t.Fatalf("global header was written: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "ok.txt")); err != nil || string(got) != "ok" {
		t.Fatalf("content = %q, err = %v", got, err)
	}
}

// The GNU tar format cannot be produced by tar.Writer for sparse files, so the
// header block is laid out by hand: a 2-byte hole followed by 2 bytes of data.
func TestExtractTarGNUSparseFile(t *testing.T) {
	block := make([]byte, 512)
	copy(block[0:], "sparse.bin")
	copy(block[100:], "0000644\x00")
	copy(block[124:], "00000000002\x00")
	copy(block[148:], "        ")
	block[156] = tar.TypeGNUSparse
	copy(block[257:], "ustar  \x00")
	copy(block[386:], "00000000002\x0000000000002\x00")
	copy(block[483:], "00000000004\x00")
	sum := 0
	for _, b := range block {
		sum += int(b)
	}
	copy(block[148:], fmt.Sprintf("%06o\x00 ", sum))
	data := make([]byte, 512)
	copy(data, "ok")
	archive := append(append(block, data...), make([]byte, 1024)...)

	dest, _ := outsideFixture(t)
	if err := ExtractTarStream(dest, bytes.NewReader(archive), false, DefaultExtractLimits()); err != nil {
		t.Fatalf("ExtractTarStream() error = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "sparse.bin")); err != nil || string(got) != "\x00\x00ok" {
		t.Fatalf("content = %q, err = %v", got, err)
	}
}

func TestExtractRestrictiveDirectoryModes(t *testing.T) {
	for _, mode := range []os.FileMode{0o555, 0o600} {
		t.Run(mode.String(), func(t *testing.T) {
			tarDest, _ := outsideFixture(t)
			tarArchive := buildTarGz(t, []tarSpec{{name: "dir/", typeflag: tar.TypeDir, mode: int64(mode)}, {name: "dir/a.txt", body: "a"}})
			if err := ExtractTarGz(tarDest, tarArchive); err != nil {
				t.Fatalf("ExtractTarGz() error = %v", err)
			}
			zipDest, _ := outsideFixture(t)
			zipArchive := buildZip(t, []zipSpec{{name: "dir/", mode: os.ModeDir | mode}, {name: "dir/a.txt", body: "a"}})
			if err := ExtractZip(zipDest, zipArchive); err != nil {
				t.Fatalf("ExtractZip() error = %v", err)
			}
			for _, dest := range []string{tarDest, zipDest} {
				info, err := os.Stat(filepath.Join(dest, "dir"))
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm()&0o700 != 0o700 {
					t.Errorf("dir mode = %v, want owner rwx", info.Mode())
				}
			}
		})
	}
}

func TestExtractRejectsFileInDirectoryPosition(t *testing.T) {
	dest, _ := outsideFixture(t)
	if err := os.WriteFile(filepath.Join(dest, "dir"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := zip.OpenReader(buildZip(t, []zipSpec{{name: "dir/a.txt", body: "a"}}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	err = ExtractZipReader(dest, &reader.Reader, DefaultExtractLimits())
	if code := mesherrors.GetCode(err); code != ErrUnsafeArchiveEntryCode {
		t.Fatalf("code = %q, err = %v", code, err)
	}
}

func TestExtractCountsCreatedDirectories(t *testing.T) {
	tests := []struct {
		name    string
		entries []string
		limit   int
		wantErr bool
	}{
		{name: "implicit parents exceed limit", entries: []string{"a/b/c/f"}, limit: 3, wantErr: true},
		{name: "implicit parents within limit", entries: []string{"a/b/c/f"}, limit: 4},
		{name: "existing parents counted once", entries: []string{"a/f", "a/g"}, limit: 3},
		{name: "negative limit selects default", entries: []string{"a/f"}, limit: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tarEntries []tarSpec
			var zipEntries []zipSpec
			for _, name := range tt.entries {
				tarEntries = append(tarEntries, tarSpec{name: name, body: "x"})
				zipEntries = append(zipEntries, zipSpec{name: name, body: "x"})
			}
			limits := ExtractLimits{MaxEntries: tt.limit}
			check := func(dest string, err error) {
				t.Helper()
				if !tt.wantErr {
					if err != nil {
						t.Fatalf("extract error = %v", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "entries") {
					t.Fatalf("err = %v, want entry limit", err)
				}
				assertOutsideEmpty(t, dest)
			}
			tarDest, _ := outsideFixture(t)
			check(tarDest, ExtractTarGzWithLimits(tarDest, buildTarGz(t, tarEntries), limits))
			zipDest, _ := outsideFixture(t)
			check(zipDest, ExtractZipWithLimits(zipDest, buildZip(t, zipEntries), limits))
		})
	}
}

func TestExtractPathDepthLimit(t *testing.T) {
	tests := []struct {
		name    string
		entry   string
		dir     bool
		wantErr bool
	}{
		{name: "nested file", entry: "chart/templates/tests/a.yaml"},
		{name: "file at cap", entry: strings.Repeat("a/", 127) + "f"},
		{name: "file over cap", entry: strings.Repeat("a/", 128) + "f", wantErr: true},
		{name: "directory over cap", entry: strings.Repeat("a/", 129), dir: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tarEntry := tarSpec{name: tt.entry, body: "x"}
			zipEntry := zipSpec{name: tt.entry, body: "x"}
			if tt.dir {
				tarEntry = tarSpec{name: tt.entry, typeflag: tar.TypeDir, mode: 0o755}
				zipEntry = zipSpec{name: tt.entry, mode: os.ModeDir | 0o755}
			}
			check := func(dest string, extract func() error) {
				t.Helper()
				err := extract()
				if !tt.wantErr {
					if err != nil {
						t.Fatalf("extract error = %v", err)
					}
					if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(tt.entry))); err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "components") {
					t.Fatalf("err = %v, want path depth limit", err)
				}
				assertOutsideEmpty(t, dest)
			}
			tarDest, _ := outsideFixture(t)
			check(tarDest, func() error { return ExtractTarGz(tarDest, buildTarGz(t, []tarSpec{tarEntry})) })
			zipDest, _ := outsideFixture(t)
			check(zipDest, func() error { return ExtractZip(zipDest, buildZip(t, []zipSpec{zipEntry})) })
		})
	}
}

// ExtractFile skips links, and nothing is written through a skipped one.
func TestExtractFileSkipsLinks(t *testing.T) {
	const body = "ok"
	for name, build := range map[string]func(outside string) string{
		"tar.gz": func(outside string) string {
			return buildTarGz(t, []tarSpec{
				{name: "link", typeflag: tar.TypeSymlink, linkname: outside},
				{name: "link/file.txt", body: body},
				{name: "ok.txt", body: body},
			})
		},
		"zip": func(outside string) string {
			return buildZip(t, []zipSpec{
				{name: "link", body: outside, mode: os.ModeSymlink | 0o777},
				{name: "link/file.txt", body: body},
				{name: "ok.txt", body: body},
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			dest, outside := outsideFixture(t)
			if err := ExtractFile(build(outside), dest); err != nil {
				t.Fatalf("ExtractFile() error = %v", err)
			}
			if info, err := os.Lstat(filepath.Join(dest, "link")); err != nil || !info.IsDir() {
				t.Errorf("link: info = %v, err = %v, want a plain folder", info, err)
			}
			for _, file := range []string{"ok.txt", filepath.Join("link", "file.txt")} {
				if got, err := os.ReadFile(filepath.Join(dest, file)); err != nil || string(got) != body {
					t.Errorf("%s = %q, %v, want %q", file, got, err, body)
				}
			}
			assertOutsideEmpty(t, outside)
		})
	}
}

// A skipped link is logged, so that a missing file has a visible cause. A link
// with an unsafe name is refused, as any other entry is.
func TestExtractFileReportsSkippedLinks(t *testing.T) {
	const target = "../shared/crd.yaml"
	for name, build := range map[string]func(link string) string{
		"tar.gz": func(link string) string {
			return buildTarGz(t, []tarSpec{{name: link, typeflag: tar.TypeSymlink, linkname: target}})
		},
		"zip": func(link string) string {
			return buildZip(t, []zipSpec{{name: link, body: target, mode: os.ModeSymlink | 0o777}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := logtest.NewGlobal()
			if err := ExtractFile(build("repo/link.yaml"), t.TempDir()); err != nil {
				t.Fatalf("ExtractFile() error = %v", err)
			}
			entry := logs.LastEntry()
			if entry == nil || !strings.Contains(entry.Message, "repo/link.yaml") || !strings.Contains(entry.Message, target) {
				t.Errorf("log entry = %v, want the path and target of the link", entry)
			}

			for _, unsafe := range []string{"../../evil", "/abs/evil"} {
				if err := ExtractFile(build(unsafe), t.TempDir()); err == nil {
					t.Errorf("ExtractFile() accepted a link named %q", unsafe)
				}
			}
		})
	}
}

func TestExtractFileReadsCompressOutputWithSymlinks(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "model.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("model.json", filepath.Join(src, "link.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var buf bytes.Buffer
	if err := Compress(src, &buf); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "model.tar.gz")
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	dest := t.TempDir()
	if err := ExtractFile(archive, dest); err != nil {
		t.Fatalf("ExtractFile() error = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "model.json")); err != nil || string(got) != "{}" {
		t.Errorf("model.json = %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "link.json")); !os.IsNotExist(err) {
		t.Errorf("link.json: err = %v, want it skipped", err)
	}
}
