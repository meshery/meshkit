package coder

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mesherr "github.com/meshery/meshkit/cmd/errorutil/internal/error"
)

func writeStrictFixture(t *testing.T, errorGo string, nextCode int) globalFlags {
	t.Helper()
	root := t.TempDir()
	pkg := filepath.Join(root, "sample")
	helpers := filepath.Join(root, "helpers")
	for _, dir := range []string{pkg, helpers} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	info, err := json.Marshal(struct {
		Name          string `json:"name"`
		Type          string `json:"type"`
		NextErrorCode int    `json:"next_error_code"`
	}{
		Name:          "sample",
		Type:          "library",
		NextErrorCode: nextCode,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "error.go"), []byte(errorGo), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helpers, "component_info.json"), info, 0o600); err != nil {
		t.Fatal(err)
	}
	return globalFlags{rootDir: root, outDir: helpers, infoDir: helpers}
}

func runErrorutil(flags globalFlags, args ...string) (string, error) {
	cmd := RootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	fullArgs := append([]string{"-d", flags.rootDir, "-i", flags.infoDir, "-o", flags.outDir}, args...)
	cmd.SetArgs(fullArgs)
	err := cmd.Execute()
	return out.String(), err
}

func assertAnalysisFilesExist(t *testing.T, outDir string) {
	t.Helper()
	files := []string{
		"errorutil_analyze_errors.json",
		"errorutil_analyze_summary.json",
		"errorutil_errors_export.json",
		"errorutil_errors_index.json",
	}
	for _, name := range files {
		path := filepath.Join(outDir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("expected output file %s: %v", path, err)
		}
		if !json.Valid(raw) {
			t.Fatalf("output file %s is not valid JSON", path)
		}
	}
}

func TestAnalyzeStrictFlagCases(t *testing.T) {
	const cleanErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const (
	ErrFirstCode  = "sample-1001"
	ErrSecondCode = "sample-1002"
)

func ErrFirst() error {
	return errors.New(ErrFirstCode, errors.Alert, []string{"First"}, []string{"First detail"}, []string{"First cause"}, []string{"First remedy"})
}

func ErrSecond() error {
	return errors.New(ErrSecondCode, errors.Alert, []string{"Second"}, []string{"Second detail"}, []string{"Second cause"}, []string{"Second remedy"})
}
`

	const dupCodeErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const (
	ErrDupOneCode = "sample-1001"
	ErrDupTwoCode = "sample-1001"
)

func ErrDupOne() error {
	return errors.New(ErrDupOneCode, errors.Alert, []string{"One"}, []string{"One detail"}, []string{"One cause"}, []string{"One remedy"})
}

func ErrDupTwo() error {
	return errors.New(ErrDupTwoCode, errors.Alert, []string{"Two"}, []string{"Two detail"}, []string{"Two cause"}, []string{"Two remedy"})
}
`

	const dupNameErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const ErrDupNameCode = "sample-1001"

func ErrDupNameA() error {
	return errors.New(ErrDupNameCode, errors.Alert, []string{"A"}, []string{"A detail"}, []string{"A cause"}, []string{"A remedy"})
}

func ErrDupNameB() error {
	return errors.New(ErrDupNameCode, errors.Alert, []string{"B"}, []string{"B detail"}, []string{"B cause"}, []string{"B remedy"})
}
`

	const callExprErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const ErrValidCode = "sample-1001"

var ErrDynamicCode = makeCode()

func makeCode() string { return "sample-1002" }

func ErrValid() error {
	return errors.New(ErrValidCode, errors.Alert, []string{"Valid"}, []string{"Valid detail"}, []string{"Valid cause"}, []string{"Valid remedy"})
}
`

	const sharedPlaceholderErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const (
	ErrPlaceholderOneCode = "replace_me"
	ErrPlaceholderTwoCode = "replace_me"
)

func ErrPlaceholderOne() error {
	return errors.New(ErrPlaceholderOneCode, errors.Alert, []string{"One"}, []string{"One detail"}, []string{"One cause"}, []string{"One remedy"})
}

func ErrPlaceholderTwo() error {
	return errors.New(ErrPlaceholderTwoCode, errors.Alert, []string{"Two"}, []string{"Two detail"}, []string{"Two cause"}, []string{"Two remedy"})
}
`

	const noIntCodesErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const ErrPlaceholderCode = "replace_me"

func ErrPlaceholder() error {
	return errors.New(ErrPlaceholderCode, errors.Alert, []string{"One"}, []string{"One detail"}, []string{"One cause"}, []string{"One remedy"})
}
`

	tests := []struct {
		name           string
		errorGo        string
		nextCode       int
		wantStrictFail bool
		wantSubstrings []string
		wantAbsent     []string
	}{
		{
			name:           "clean fixture passes in both modes",
			errorGo:        cleanErrorGo,
			nextCode:       1003,
			wantStrictFail: false,
		},
		{
			name:           "duplicate integer error codes fail strict mode",
			errorGo:        dupCodeErrorGo,
			nextCode:       1002,
			wantStrictFail: true,
			wantSubstrings: []string{"duplicate integer error codes", "1001", "ErrDupOneCode", "ErrDupTwoCode"},
			wantAbsent:     []string{"duplicate error code names", "next_error_code", "call expressions"},
		},
		{
			name:           "duplicate error code names fail strict mode",
			errorGo:        dupNameErrorGo,
			nextCode:       1002,
			wantStrictFail: true,
			wantSubstrings: []string{"duplicate error code names", "ErrDupNameCode"},
			wantAbsent:     []string{"duplicate integer error codes", "next_error_code", "call expressions"},
		},
		{
			name:           "next_error_code equal to max_code fails strict mode",
			errorGo:        cleanErrorGo,
			nextCode:       1002,
			wantStrictFail: true,
			wantSubstrings: []string{"next_error_code", "1002"},
			wantAbsent:     []string{"duplicate integer error codes", "duplicate error code names", "call expressions"},
		},
		{
			name:           "next_error_code lower than max_code fails strict mode",
			errorGo:        cleanErrorGo,
			nextCode:       1000,
			wantStrictFail: true,
			wantSubstrings: []string{"next_error_code", "1000", "1002"},
			wantAbsent:     []string{"duplicate integer error codes", "duplicate error code names", "call expressions"},
		},
		{
			name:           "call expression error code fails strict mode",
			errorGo:        callExprErrorGo,
			nextCode:       1002,
			wantStrictFail: true,
			wantSubstrings: []string{"call expressions", "ErrDynamicCode"},
			wantAbsent:     []string{"duplicate integer error codes", "duplicate error code names", "next_error_code"},
		},
		{
			name:           "shared replace_me placeholders do not fail duplicate integer code check",
			errorGo:        sharedPlaceholderErrorGo,
			nextCode:       1001,
			wantStrictFail: false,
		},
		{
			name:           "fixture with no integer codes passes strict mode",
			errorGo:        noIntCodesErrorGo,
			nextCode:       1,
			wantStrictFail: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Default mode must preserve exit 0 for every fixture here.
			defaultFlags := writeStrictFixture(t, tt.errorGo, tt.nextCode)
			if out, err := runErrorutil(defaultFlags, "analyze"); err != nil {
				t.Fatalf("analyze without --strict failed unexpectedly: %v\noutput:\n%s", err, out)
			}
			assertAnalysisFilesExist(t, defaultFlags.outDir)

			// Strict mode checks each condition independently.
			strictFlags := writeStrictFixture(t, tt.errorGo, tt.nextCode)
			out, err := runErrorutil(strictFlags, "analyze", "--strict")
			assertAnalysisFilesExist(t, strictFlags.outDir)

			if !tt.wantStrictFail {
				if err != nil {
					t.Fatalf("analyze --strict failed unexpectedly: %v\noutput:\n%s", err, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("analyze --strict succeeded, want error containing %v", tt.wantSubstrings)
			}
			if strings.Contains(out, "Usage:") {
				t.Errorf("analyze --strict printed usage block on failure:\n%s", out)
			}
			for _, want := range tt.wantSubstrings {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing expected substring %q", err.Error(), want)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(err.Error(), absent) {
					t.Errorf("error %q unexpectedly contains %q", err.Error(), absent)
				}
			}
		})
	}
}

func TestAnalyzeStrictMultipleFindingsAndInvalidNewV3(t *testing.T) {
	const multiErrorGo = `package sample

import "github.com/meshery/meshkit/errors"

const (
	ErrDupOneCode   = "sample-1001"
	ErrDupTwoCode   = "sample-1001"
	ErrDupNameCode  = "sample-1002"
	ErrBadNewV3Code = "sample-1003"
)

var ErrCallCode = makeCode()

func makeCode() string { return "sample-1004" }

func ErrDupOne() error {
	return errors.New(ErrDupOneCode, errors.Alert, []string{"One"}, []string{"One"}, []string{"Cause"}, []string{"Remedy"})
}

func ErrDupTwo() error {
	return errors.New(ErrDupTwoCode, errors.Alert, []string{"Two"}, []string{"Two"}, []string{"Cause"}, []string{"Remedy"})
}

func ErrDupNameA() error {
	return errors.New(ErrDupNameCode, errors.Alert, []string{"A"}, []string{"A"}, []string{"Cause"}, []string{"Remedy"})
}

func ErrDupNameB() error {
	return errors.New(ErrDupNameCode, errors.Alert, []string{"B"}, []string{"B"}, []string{"Cause"}, []string{"Remedy"})
}

func ErrBadNewV3() error {
	return errors.NewV3(ErrBadNewV3Code, errors.Alert, []string{"Bad"}, []string{}, nil)
}
`

	// Strict mode reports all strict findings plus invalid NewV3 and still writes all output files.
	strictFlags := writeStrictFixture(t, multiErrorGo, 1003)
	out, err := runErrorutil(strictFlags, "analyze", "--strict")
	assertAnalysisFilesExist(t, strictFlags.outDir)
	if err == nil {
		t.Fatal("analyze --strict succeeded on fixture with multiple findings, want error")
	}
	if strings.Contains(out, "Usage:") {
		t.Errorf("analyze --strict printed usage block on failure:\n%s", out)
	}
	for _, want := range []string{
		"1 invalid errors.NewV3 definition(s)",
		"ErrBadNewV3Code",
		"duplicate integer error codes",
		"1001",
		"ErrDupOneCode",
		"ErrDupTwoCode",
		"duplicate error code names",
		"ErrDupNameCode",
		"next_error_code (1003)",
		"1003",
		"call expressions",
		"ErrCallCode",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("strict error missing %q:\n%v", want, err)
		}
	}

	var summary struct {
		MaxCode            int                 `json:"max_code"`
		NextCode           int                 `json:"next_code"`
		DuplicateCodes     map[string][]string `json:"duplicate_codes"`
		DuplicateNames     []string            `json:"duplicate_names"`
		CallExprCodes      []string            `json:"call_expr_codes"`
		InvalidDefinitions map[string][]string `json:"invalid_definitions"`
	}
	readJSON(t, filepath.Join(strictFlags.outDir, "errorutil_analyze_summary.json"), &summary)
	if summary.MaxCode != 1003 || summary.NextCode != 1003 {
		t.Errorf("summary max/next = %d/%d, want 1003/1003", summary.MaxCode, summary.NextCode)
	}
	if len(summary.DuplicateCodes["1001"]) != 2 || len(summary.DuplicateNames) != 1 || len(summary.CallExprCodes) != 1 || len(summary.InvalidDefinitions) != 1 {
		t.Errorf("summary missing expected findings: %+v", summary)
	}

	// Default mode still fails only for invalid NewV3 definitions.
	defaultFlags := writeStrictFixture(t, multiErrorGo, 1003)
	_, err = runErrorutil(defaultFlags, "analyze")
	assertAnalysisFilesExist(t, defaultFlags.outDir)
	if err == nil {
		t.Fatal("analyze without --strict succeeded with invalid NewV3 definition, want error")
	}
	if !strings.Contains(err.Error(), "ErrBadNewV3Code") {
		t.Errorf("default error missing ErrBadNewV3Code:\n%v", err)
	}
	if strings.Contains(err.Error(), "strict analysis failed") {
		t.Errorf("default error unexpectedly reported strict analysis failure:\n%v", err)
	}
}

func TestAnalyzeStrictOnlyOnAnalyzeAndPreservesUpdateCheck(t *testing.T) {
	root := RootCommand()
	if root.PersistentFlags().Lookup("strict") != nil || root.Flags().Lookup("strict") != nil {
		t.Fatal("--strict must not be registered on the root command")
	}
	for _, sub := range root.Commands() {
		hasStrict := sub.Flags().Lookup("strict") != nil
		if sub.Name() == "analyze" && !hasStrict {
			t.Fatal("--strict must be registered on analyze")
		}
		if sub.Name() != "analyze" && hasStrict {
			t.Fatalf("--strict must not be registered on %s", sub.Name())
		}
	}

	// analyze --help documents --strict.
	helpFlags := writeStrictFixture(t, `package sample`, 1001)
	helpOut, err := runErrorutil(helpFlags, "analyze", "--help")
	if err != nil {
		t.Fatalf("analyze --help failed: %v", err)
	}
	if !strings.Contains(helpOut, "--strict") {
		t.Errorf("analyze --help does not mention --strict:\n%s", helpOut)
	}

	// update allocates placeholders as before and rejects --strict.
	const placeholderGo = `package sample

import "github.com/meshery/meshkit/errors"

const ErrPlaceholderCode = "replace_me"

func ErrPlaceholder() error {
	return errors.New(ErrPlaceholderCode, errors.Alert, []string{"P"}, []string{"P"}, []string{"C"}, []string{"R"})
}
`
	updateFlags := writeStrictFixture(t, placeholderGo, 1001)
	if _, err := runErrorutil(updateFlags, "update", "--strict"); err == nil {
		t.Fatal("update --strict succeeded, want unknown flag error")
	}
	if out, err := runErrorutil(updateFlags, "update"); err != nil {
		t.Fatalf("update failed: %v\noutput:\n%s", err, out)
	}
	updated, err := os.ReadFile(filepath.Join(updateFlags.rootDir, "sample", "error.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), `"sample-1001"`) {
		t.Errorf("update did not allocate sample-1001:\n%s", updated)
	}

	// check still rejects --strict and preserves baseline validation.
	dir := t.TempDir()
	bErr := filepath.Join(dir, "b.json")
	cErr := filepath.Join(dir, "c.json")
	payload, err := json.Marshal(mesherr.InfoAll{Entries: []mesherr.Info{{Name: "ErrOld", Code: "1000", CodeIsInt: true}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{bErr, cErr} {
		if err := os.WriteFile(p, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runErrorutil(updateFlags, "check", "--strict", bErr, cErr); err == nil {
		t.Fatal("check --strict succeeded, want unknown flag error")
	}
	if out, err := runErrorutil(updateFlags, "check", bErr, cErr); err != nil {
		t.Fatalf("check failed on unchanged baseline/current: %v\noutput:\n%s", err, out)
	}
}
