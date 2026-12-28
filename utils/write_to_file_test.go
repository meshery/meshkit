package utils

import (
	"errors"
	"strings"
	"testing"
)

type failingWriter struct{ closed bool }

func (f *failingWriter) Write([]byte) (int, error)       { return 0, errors.New("disk full") }
func (f *failingWriter) WriteString(string) (int, error) { return 0, errors.New("disk full") }
func (f *failingWriter) Close() error                    { f.closed = true; return nil }

func TestWriteToFileClosesFileOnWriteError(t *testing.T) {
	f := &failingWriter{}
	original := createWritableFile
	createWritableFile = func(string) (fileWriter, error) { return f, nil }
	t.Cleanup(func() { createWritableFile = original })

	if err := WriteToFile("unused", "data"); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("expected the write error to be returned, got %v", err)
	}
	if !f.closed {
		t.Fatal("file was not closed after write failure")
	}
}

// writeAndCloseFailingWriter fails both writing and closing, so both errors must be kept.
type writeAndCloseFailingWriter struct {
	closed bool
}

func (f *writeAndCloseFailingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }
func (f *writeAndCloseFailingWriter) WriteString(string) (int, error) {
	return 0, errors.New("disk full")
}
func (f *writeAndCloseFailingWriter) Close() error {
	f.closed = true
	return errors.New("close failed")
}

// TestWriteToFileKeepsWriteAndCloseErrors verifies that when both the write and
// the close fail, neither error is swallowed: the returned error keeps both.
func TestWriteToFileKeepsWriteAndCloseErrors(t *testing.T) {
	f := &writeAndCloseFailingWriter{}
	original := createWritableFile
	createWritableFile = func(string) (fileWriter, error) { return f, nil }
	t.Cleanup(func() { createWritableFile = original })

	err := WriteToFile("unused", "data")
	if err == nil {
		t.Fatal("expected an error when both write and close fail")
	}
	if !f.closed {
		t.Fatal("file was not closed after write failure")
	}
	msg := err.Error()
	if !strings.Contains(msg, "disk full") {
		t.Fatalf("expected the write error to be preserved, got %v", err)
	}
	if !strings.Contains(msg, "close failed") {
		t.Fatalf("expected the close error to be preserved, got %v", err)
	}
}
