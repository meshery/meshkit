//go:build unix

package archive

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDestinationPermissions(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	for _, tc := range []struct {
		name              string
		dir, file         os.FileMode
		wantDir, wantFile os.FileMode
	}{
		{"default", 0, 0, 0755, 0644},
		{"explicit", 0700, 0600, 0700, 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir()
			dst, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()
			if err := dst.Directory("chart", tc.dir); err != nil {
				t.Fatal(err)
			}
			if err := dst.File("chart/values.yaml", tc.file, func(io.Writer) error { return nil }); err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]os.FileMode{"chart": tc.wantDir, "chart/values.yaml": tc.wantFile} {
				info, err := os.Stat(filepath.Join(path, filepath.FromSlash(name)))
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Errorf("%s permissions = %04o, want %04o", name, got, want)
				}
			}
		})
	}
}
