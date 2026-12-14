package csv

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
)

type mappedRow struct {
	Name string `json:"name"`
	Age  string `json:"person_age"`
}

type numericAgeRow struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func TestNewCSVParserReturnsWrappedReadErrorForMissingFiles(t *testing.T) {
	_, err := NewCSVParser[mappedRow](filepath.Join(t.TempDir(), "missing.csv"), 0, nil, nil)
	if err == nil {
		t.Fatal("expected NewCSVParser to return an error for a missing file")
	}
	if got := meshkiterrors.GetCode(err); got != utils.ErrReadFileCode {
		t.Fatalf("expected error code %q, got %q", utils.ErrReadFileCode, got)
	}
}

func TestExtractCols(t *testing.T) {
	t.Run("reads the configured header row", func(t *testing.T) {
		path := writeCSVFixture(t, "Name,Age,Include\nAlice,30,yes\n")
		parser, err := NewCSVParser[mappedRow](path, 0, nil, nil)
		if err != nil {
			t.Fatalf("NewCSVParser() returned error: %v", err)
		}
		t.Cleanup(func() { _ = parser.Close() })

		cols, err := parser.ExtractCols(0)
		if err != nil {
			t.Fatalf("ExtractCols() returned error: %v", err)
		}
		if err := parser.Close(); err != nil {
			t.Fatalf("Close() returned error: %v", err)
		}

		if len(cols) != 3 {
			t.Fatalf("expected 3 columns, got %d", len(cols))
		}
		if cols[0] != "Name" || cols[1] != "Age" || cols[2] != "Include" {
			t.Fatalf("unexpected columns: %#v", cols)
		}
	})

	t.Run("wraps read errors when the header row is missing", func(t *testing.T) {
		path := writeCSVFixture(t, "Name,Age\n")
		parser, err := NewCSVParser[mappedRow](path, 0, nil, nil)
		if err != nil {
			t.Fatalf("NewCSVParser() returned error: %v", err)
		}
		t.Cleanup(func() { _ = parser.Close() })

		_, err = parser.ExtractCols(1)
		if err == nil {
			t.Fatal("expected ExtractCols to return an error when the requested header row is missing")
		}
		if err := parser.Close(); err != nil {
			t.Fatalf("Close() returned error: %v", err)
		}
		if got := meshkiterrors.GetCode(err); got != utils.ErrReadFileCode {
			t.Fatalf("expected error code %q, got %q", utils.ErrReadFileCode, got)
		}
	})
}

func TestParseAppliesPredicateAndColumnMapping(t *testing.T) {
	path := writeCSVFixture(t, "Name,Age,Include\nAlice,30,yes\nBob,40,no\nCharlie,50,yes\n")
	parser, err := NewCSVParser[mappedRow](
		path,
		0,
		map[string]string{"Age": "person_age"},
		func(columns []string, currentRow []string) bool {
			return currentRow[2] == "yes"
		},
	)
	if err != nil {
		t.Fatalf("NewCSVParser() returned error: %v", err)
	}

	rows := make(chan mappedRow, 3)
	errs := make(chan error, 1)
	if err := parser.Parse(rows, errs); err != nil {
		t.Fatalf("Parse() returned error: %v", err)
	}

	select {
	case err := <-errs:
		t.Fatalf("did not expect parse errors, got %v", err)
	default:
	}

	if len(rows) != 2 {
		t.Fatalf("expected 2 parsed rows, got %d", len(rows))
	}

	first := <-rows
	second := <-rows
	if first.Name != "Alice" || first.Age != "30" {
		t.Fatalf("unexpected first row: %#v", first)
	}
	if second.Name != "Charlie" || second.Age != "50" {
		t.Fatalf("unexpected second row: %#v", second)
	}

	select {
	case <-parser.Context.Done():
	default:
		t.Fatal("expected parser context to be canceled after Parse returns")
	}
}

func TestParseSendsMarshalErrorsToErrorChannel(t *testing.T) {
	path := writeCSVFixture(t, "Name,Age\nAlice,not-a-number\n")
	parser, err := NewCSVParser[numericAgeRow](
		path,
		0,
		nil,
		func(columns []string, currentRow []string) bool {
			return true
		},
	)
	if err != nil {
		t.Fatalf("NewCSVParser() returned error: %v", err)
	}

	rows := make(chan numericAgeRow, 1)
	errs := make(chan error, 1)
	if err := parser.Parse(rows, errs); err != nil {
		t.Fatalf("Parse() returned error: %v", err)
	}

	if len(rows) != 0 {
		t.Fatalf("expected no successfully parsed rows, got %d", len(rows))
	}

	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("expected a non-nil marshal error")
		}
	default:
		t.Fatal("expected Parse to send a marshal error to the error channel")
	}
}

func TestParseWrapsCSVReadErrors(t *testing.T) {
	path := writeCSVFixture(t, "Name,Age\n\"Alice,30\n")
	parser, err := NewCSVParser[mappedRow](
		path,
		0,
		nil,
		func(columns []string, currentRow []string) bool {
			return true
		},
	)
	if err != nil {
		t.Fatalf("NewCSVParser() returned error: %v", err)
	}

	err = parser.Parse(make(chan mappedRow, 1), make(chan error, 1))
	if err == nil {
		t.Fatal("expected Parse to return a read error for malformed CSV data")
	}
	if got := meshkiterrors.GetCode(err); got != utils.ErrReadFileCode {
		t.Fatalf("expected error code %q, got %q", utils.ErrReadFileCode, got)
	}
}

func writeCSVFixture(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "test.csv")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write CSV fixture: %v", err)
	}

	return path
}

func TestCSVCloseAndDescriptorRelease(t *testing.T) {
	t.Run("Close releases descriptor, cancels context, and is idempotent", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("Name,Age,Include\n")
		// Exceed csv.Reader's 4 KiB bufio buffer so subsequent reads must hit the underlying file.
		row := "Alice," + strings.Repeat("x", 120) + ",yes\n"
		for i := 0; i < 80; i++ {
			sb.WriteString(row)
		}
		path := writeCSVFixture(t, sb.String())

		parser, err := NewCSVParser[mappedRow](path, 0, nil, func(_ []string, _ []string) bool {
			return true
		})
		if err != nil {
			t.Fatalf("NewCSVParser() returned error: %v", err)
		}

		if _, err := parser.ExtractCols(0); err != nil {
			t.Fatalf("ExtractCols() returned error: %v", err)
		}
		if err := parser.Close(); err != nil {
			t.Fatalf("first Close() returned error: %v", err)
		}
		if err := parser.Close(); err != nil {
			t.Fatalf("second Close() returned error: %v", err)
		}

		select {
		case <-parser.Context.Done():
		default:
			t.Fatal("expected Close() to cancel parser context")
		}
		assertDescriptorClosed(t, parser)

		rows := make(chan mappedRow, 100)
		errs := make(chan error, 1)
		err = parser.Parse(rows, errs)
		if err == nil {
			t.Fatal("expected Parse() after Close() to fail reading from closed file")
		}
		if got := meshkiterrors.GetCode(err); got != utils.ErrReadFileCode {
			t.Fatalf("expected error code %q, got %q", utils.ErrReadFileCode, got)
		}
		if !strings.Contains(err.Error(), os.ErrClosed.Error()) {
			t.Fatalf("expected error to wrap closed-file error %q, got %v", os.ErrClosed.Error(), err)
		}
		removeClosedCSVFixture(t, path)
	})

	t.Run("nil receiver Close is a no-op", func(t *testing.T) {
		var nilParser *CSV[mappedRow]
		if err := nilParser.Close(); err != nil {
			t.Fatalf("nil Close() returned error: %v", err)
		}
	})

	t.Run("Parse automatically closes file descriptor on completion and failure", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			lineForColNo int
			content      string
			wantErr      bool
		}{
			{
				name:         "success",
				lineForColNo: 0,
				content:      "Name,Age,Include\nAlice,30,yes\n",
				wantErr:      false,
			},
			{
				name:         "header read failure",
				lineForColNo: 2,
				content:      "Name,Age\n",
				wantErr:      true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := writeCSVFixture(t, tc.content)
				parser, err := NewCSVParser[mappedRow](path, tc.lineForColNo, nil, func(_ []string, _ []string) bool {
					return true
				})
				if err != nil {
					t.Fatalf("NewCSVParser() returned error: %v", err)
				}

				rows := make(chan mappedRow, 2)
				errs := make(chan error, 1)
				err = parser.Parse(rows, errs)
				if tc.wantErr && err == nil {
					t.Fatal("expected Parse() to fail")
				}
				if !tc.wantErr && err != nil {
					t.Fatalf("Parse() returned unexpected error: %v", err)
				}
				assertDescriptorClosed(t, parser)
				removeClosedCSVFixture(t, path)
			})
		}
	})
}

func assertDescriptorClosed[E any](t *testing.T, parser *CSV[E]) {
	t.Helper()

	f, ok := parser.file.(*os.File)
	if !ok {
		t.Fatalf("expected *os.File backing parser, got %T", parser.file)
	}
	if _, statErr := f.Stat(); !errors.Is(statErr, os.ErrClosed) {
		// On Windows, os.File.Stat calls GetFileType on the invalidated handle and returns
		// ERROR_INVALID_HANDLE (errno 6) rather than os.ErrClosed.
		if runtime.GOOS != "windows" || !errors.Is(statErr, syscall.Errno(6)) {
			t.Fatalf("expected Stat() on closed descriptor to return %v, got %v", os.ErrClosed, statErr)
		}
	}
	var buf [1]byte
	if _, readErr := f.Read(buf[:]); !errors.Is(readErr, os.ErrClosed) {
		t.Fatalf("expected Read() on closed descriptor to return %v, got %v", os.ErrClosed, readErr)
	}
}

func removeClosedCSVFixture(t *testing.T, path string) {
	t.Helper()

	// Unix os.Remove unlinks the directory entry and succeeds even on open files,
	// so Stat/Read prove closure cross-platform while os.Remove catches handle leaks on Windows.
	if err := os.Remove(path); err != nil {
		t.Fatalf("expected file descriptor to be closed so remove succeeds, got %v", err)
	}
}
