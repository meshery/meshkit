// Package archive writes extracted entries relative to a single destination.
package archive

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Destination confines directory creation and file writes to the extraction root.
type Destination struct{ root *os.Root }

func Open(path string) (*Destination, error) {
	if err := os.MkdirAll(path, 0755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return &Destination{root: root}, nil
}

func (d *Destination) Close() error { return d.root.Close() }

func entryPath(name string) (string, error) {
	path := filepath.FromSlash(name)
	if !filepath.IsLocal(path) {
		return "", fmt.Errorf("invalid archive entry path %q", name)
	}
	return filepath.Clean(path), nil
}

func (d *Destination) Directory(name string, mode os.FileMode) error {
	path, err := entryPath(name)
	if err != nil {
		return err
	}
	if path == "." {
		return nil
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0755
	}
	return d.root.MkdirAll(path, perm)
}

// File creates or truncates one regular file and closes it before returning.
func (d *Destination) File(name string, mode os.FileMode, write func(io.Writer) error) error {
	path, err := entryPath(name)
	if err != nil {
		return err
	}
	if err := d.root.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0644
	}
	f, err := d.root.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	err = write(f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
