package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunSyncsGoModAndPreservesPermissions(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mod")
	dest := filepath.Join(dir, "dest.mod")

	srcContent := "module example.com/src\n\ngo 1.26.0\n\nrequire (\n\tgithub.com/pkg/errors v0.9.1\n)\n"
	destContent := "module example.com/dest\n\ngo 1.26.0\n\nrequire (\n\tgithub.com/pkg/errors v0.8.0\n)\n"

	if err := os.WriteFile(src, []byte(srcContent), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := os.WriteFile(dest, []byte(destContent), 0o640); err != nil {
		t.Fatalf("write dest: %v", err)
	}
	if err := os.Chmod(dest, 0o640); err != nil {
		t.Fatalf("chmod dest: %v", err)
	}

	g, err := run(src, dest, false)
	if err != nil {
		t.Fatalf("run() returned unexpected error: %v", err)
	}
	if g == nil {
		t.Fatal("expected non-nil GoMod result")
	}

	gotBytes, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "\tgithub.com/pkg/errors v0.9.1") {
		t.Errorf("expected require to be updated to v0.9.1, got:\n%s", got)
	}
	if !strings.Contains(got, "\tgithub.com/pkg/errors => github.com/pkg/errors v0.9.1") {
		t.Errorf("expected replace pin to v0.9.1, got:\n%s", got)
	}

	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("stat dest: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o111 != 0 {
		t.Errorf("expected dest not to have execute bits set, got %#o", perm)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o640 {
			t.Errorf("expected dest permission 0640 to be preserved, got %#o", perm)
		}
	}

	// Both source and destination handles must be closed so callers/OS can remove/rename them immediately.
	if err := os.Remove(src); err != nil {
		t.Errorf("expected src handle to be closed before Remove: %v", err)
	}
	if err := os.Remove(dest); err != nil {
		t.Errorf("expected dest handle to be closed before Remove: %v", err)
	}
}

func TestRunThrowErrOnMismatchLeavesDestUnchanged(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mod")
	dest := filepath.Join(dir, "dest.mod")

	srcContent := "module example.com/src\n\ngo 1.26.0\n\nrequire (\n\tgithub.com/pkg/errors v0.9.1\n)\n"
	destContent := "module example.com/dest\n\ngo 1.26.0\n\nrequire (\n\tgithub.com/pkg/errors v0.8.0\n)\n"

	if err := os.WriteFile(src, []byte(srcContent), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := os.WriteFile(dest, []byte(destContent), 0o644); err != nil {
		t.Fatalf("write dest: %v", err)
	}

	if _, err := run(src, dest, true); err == nil {
		t.Fatal("expected run(..., true) to fail on version mismatch")
	}

	gotBytes, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	if string(gotBytes) != destContent {
		t.Errorf("expected dest to remain unchanged on --err failure, got:\n%s", string(gotBytes))
	}
}

func TestRunMissingFilesReturnError(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mod")
	missing := filepath.Join(dir, "missing.mod")

	if _, err := run(missing, missing, false); err == nil {
		t.Fatal("expected error when src does not exist")
	}

	if err := os.WriteFile(src, []byte("module example.com/src\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if _, err := run(src, missing, false); err == nil {
		t.Fatal("expected error when dest does not exist")
	}
}
