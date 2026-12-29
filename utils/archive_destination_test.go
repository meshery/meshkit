package utils

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	mesherrors "github.com/meshery/meshkit/errors"
)

func TestExtractRejectsSymlinkDestination(t *testing.T) {
	zipPath := buildZip(t, []zipSpec{{name: "f", body: "zip"}})
	tarPath := buildTarGz(t, []tarSpec{{name: "f", body: "tar"}})
	tarData, err := os.ReadFile(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	zipReader, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zipReader.Close()

	extractors := []struct {
		name string
		run  func(string) error
	}{
		{"ExtractZip", func(d string) error { return ExtractZip(d, zipPath) }},
		{"ExtractTarGz", func(d string) error { return ExtractTarGz(d, tarPath) }},
		{"ExtractZipReader", func(d string) error { return ExtractZipReader(d, &zipReader.Reader, DefaultExtractLimits()) }},
		{"ExtractTarStream", func(d string) error {
			return ExtractTarStream(d, bytes.NewReader(tarData), true, DefaultExtractLimits())
		}},
		{"ExtractTarStreamSkipLinks", func(d string) error {
			return ExtractTarStreamSkipLinks(d, bytes.NewReader(tarData), true, DefaultExtractLimits())
		}},
		{"ExtractFile zip", func(d string) error { return ExtractFile(zipPath, d) }},
		{"ExtractFile tar", func(d string) error { return ExtractFile(tarPath, d) }},
	}
	for _, ex := range extractors {
		t.Run(ex.name, func(t *testing.T) {
			for _, suffix := range []string{"", string(os.PathSeparator)} {
				base := t.TempDir()
				target := filepath.Join(base, "target")
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(base, "link")
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				err := ex.run(link + suffix)
				if err == nil {
					t.Fatalf("extraction into symlink destination %q succeeded", link+suffix)
				}
				if got := mesherrors.GetCode(err); got != ErrUnsafeArchiveEntryCode {
					t.Errorf("error code = %q, want %q; err = %v", got, ErrUnsafeArchiveEntryCode, err)
				}
				entries, err := os.ReadDir(target)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Errorf("extraction wrote %d entries into symlink target", len(entries))
				}
			}

			base := t.TempDir()
			parent := filepath.Join(base, "parent")
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			parentLink := filepath.Join(base, "parent-link")
			if err := os.Symlink(parent, parentLink); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if err := ex.run(filepath.Join(parentLink, "dest")); err != nil {
				t.Errorf("destination below a symlinked parent: %v", err)
			}
			if _, err := os.Stat(filepath.Join(parent, "dest", "f")); err != nil {
				t.Errorf("extracted file: %v", err)
			}
		})
	}
}

func TestExtractDestinationParentTraversalAfterSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows path cleaning resolves parent components differently")
	}
	tarPath := buildTarGz(t, []tarSpec{{name: "f", body: "tar"}})
	zipPath := buildZip(t, []zipSpec{{name: "f", body: "zip"}})
	for _, format := range []string{"tar", "zip"} {
		t.Run(format, func(t *testing.T) {
			base := t.TempDir()
			real := filepath.Join(base, "real")
			if err := os.MkdirAll(filepath.Join(real, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(base, "parent")
			if err := os.Symlink(filepath.Join(real, "sub"), link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			extract := func(dest string) error {
				if format == "tar" {
					return ExtractTarGz(dest, tarPath)
				}
				return ExtractZip(dest, zipPath)
			}
			sep := string(os.PathSeparator)
			dest := link + sep + ".." + sep + "dest"
			if err := extract(dest); err != nil {
				t.Fatalf("extract into %q: %v", dest, err)
			}
			if _, err := os.Stat(filepath.Join(real, "dest", "f")); err != nil {
				t.Fatal(err)
			}
			finalLink := filepath.Join(real, "final")
			if err := os.Symlink(filepath.Join(real, "dest"), finalLink); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"", sep, sep + ".", sep + "." + sep} {
				err := extract(link + sep + ".." + sep + "final" + suffix)
				if got := mesherrors.GetCode(err); err == nil || got != ErrUnsafeArchiveEntryCode {
					t.Errorf("symlink destination with suffix %q: code = %q, err = %v", suffix, got, err)
				}
			}
		})
	}
}
