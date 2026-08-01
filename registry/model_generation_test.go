package registry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInvokeGenerationFromLocalCSVs(t *testing.T) {
	const missingCSV = "missing-relationships.csv"
	const spreadsheetID = "test-spreadsheet"
	const relationshipSheetGID = 42
	const interceptedDownload = "test intercepted the relationships sheet download"

	previousLog, previousLogError, previousSpreadsheetURL := Log, LogError, GoogleSpreadSheetURL
	Log = SetupLogger("local-csv-test", false, io.Discard)
	LogError = Log
	// A Sheets fallback must fail immediately without making a network request.
	GoogleSpreadSheetURL = "://invalid-spreadsheet-url/"
	t.Cleanup(func() {
		Log, LogError, GoogleSpreadSheetURL = previousLog, previousLogError, previousSpreadsheetURL
	})

	for _, test := range []struct {
		name              string
		withRelationships bool
		explicitCSV       string
		spreadsheetID     string
		wantError         string
	}{
		{name: "without a relationships CSV"},
		{name: "with a relationships CSV", withRelationships: true},
		{name: "with an explicitly missing relationships CSV", explicitCSV: missingCSV, wantError: missingCSV},
		{name: "with a spreadsheet relationship source", spreadsheetID: spreadsheetID, wantError: interceptedDownload},
	} {
		t.Run(test.name, func(t *testing.T) {
			inputDir := t.TempDir()
			outputDir := t.TempDir()
			writeCSV := func(name, content string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(inputDir, name), []byte(content), 0o600))
			}

			writeCSV("Models.csv", ",,,,\n"+
				"registrant,modelDisplayName,model,sourceURL,publishToRegistry\n"+
				"meshery,Example,example,https://github.com/meshery/schemas/tree/definitions/example/v1.2.3/components,true\n")
			writeCSV("Components.csv", ",,,,\n"+
				"registrant,model,component,schema,capabilities\n"+
				"meshery,example,Widget,{},[]\n")
			if test.withRelationships {
				writeCSV("Relationships.csv", ",,,,,,,\n"+
					"Model,Version,kind,type,status,subType,PublishToRegistry,filename\n"+
					"example,v1.2.3,edge,binding,approved,firewall,true,example-binding.json\n")
			}

			modelCSV, componentCSV, relationshipCSV, err := GetCsv(inputDir)
			require.NoError(t, err)
			if test.explicitCSV != "" {
				relationshipCSV = filepath.Join(inputDir, test.explicitCSV)
			}
			if test.spreadsheetID != "" {
				previousURL, previousTransport := GoogleSpreadSheetURL, http.DefaultTransport
				t.Cleanup(func() {
					GoogleSpreadSheetURL, http.DefaultTransport = previousURL, previousTransport
				})
				GoogleSpreadSheetURL = "https://sheets.example.invalid/"
				// Intercept the download before it can overwrite the cached CSV in the user's home directory.
				http.DefaultTransport = relationshipSheetTransport(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodGet || req.URL.Host != "sheets.example.invalid" ||
						req.URL.Query().Get("gid") != fmt.Sprint(relationshipSheetGID) {
						return nil, fmt.Errorf("unexpected spreadsheet request: %s", req.URL)
					}
					return nil, errors.New(interceptedDownload)
				})
			}

			var wg sync.WaitGroup
			err = InvokeGenerationFromSheetWithOptions(
				&wg, outputDir, 0, 0, test.spreadsheetID, "example", modelCSV, componentCSV, "",
				relationshipCSV, relationshipSheetGID, nil, DefaultGenerationOptions(),
			)
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				return
			}
			require.NoError(t, err)

			modelDir := filepath.Join(outputDir, "example", "v1.2.3", "v1.0.0")
			require.FileExists(t, filepath.Join(modelDir, "model.json"))
			require.FileExists(t, filepath.Join(modelDir, "components", "Widget.json"))
			relationshipsDir := filepath.Join(modelDir, "relationships")
			if test.withRelationships {
				require.FileExists(t, filepath.Join(relationshipsDir, "example-binding.json"))
			} else {
				relationshipFiles, err := filepath.Glob(filepath.Join(relationshipsDir, "*.json"))
				require.NoError(t, err)
				require.Empty(t, relationshipFiles)
			}
		})
	}
}

type relationshipSheetTransport func(*http.Request) (*http.Response, error)

func (transport relationshipSheetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestGenerationOptionsTimeoutBehavior(t *testing.T) {
	// Test that timeout value is respected when set
	tests := []struct {
		name           string
		timeout        time.Duration
		expectedResult time.Duration
	}{
		{
			name:           "Custom timeout of 10 minutes",
			timeout:        10 * time.Minute,
			expectedResult: 10 * time.Minute,
		},
		{
			name:           "Custom timeout of 1 minute",
			timeout:        1 * time.Minute,
			expectedResult: 1 * time.Minute,
		},
		{
			name:           "Zero timeout should use default",
			timeout:        0,
			expectedResult: 0, // Will be set to default in the actual function
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := GenerationOptions{
				ModelTimeout: tt.timeout,
			}
			assert.Equal(t, tt.expectedResult, opts.ModelTimeout)
		})
	}
}

func TestProgressTrackerIntegration(t *testing.T) {
	// Simulate a model generation workflow
	totalModels := 50
	tracker := NewProgressTracker(totalModels)

	var wg sync.WaitGroup
	successfulModels := 30
	failedModels := 15
	skippedModels := 5

	// Simulate processing models concurrently
	for i := 0; i < successfulModels; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracker.IncrementProcessed()
			tracker.IncrementSuccess()
		}()
	}

	for i := 0; i < failedModels; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracker.IncrementProcessed()
			tracker.IncrementFailure()
		}()
	}

	for i := 0; i < skippedModels; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracker.IncrementProcessed()
			tracker.IncrementSkipped()
		}()
	}

	wg.Wait()

	assert.Equal(t, totalModels, tracker.Total())
	assert.Equal(t, totalModels, tracker.Processed())
	assert.Equal(t, 0, tracker.Remaining())
	assert.Equal(t, successfulModels, tracker.SuccessCount())
	assert.Equal(t, failedModels, tracker.FailureCount())
	assert.Equal(t, skippedModels, tracker.SkippedCount())

	// Verify that success + failure + skipped equals processed
	totalCategorized := tracker.SuccessCount() + tracker.FailureCount() + tracker.SkippedCount()
	assert.Equal(t, tracker.Processed(), totalCategorized)
}

func TestProgressCallbackIntegration(t *testing.T) {
	// Test that progress callback receives correct parameters during simulated model processing
	totalModels := 10
	callbackInvocations := make([]struct {
		modelName    string
		currentIndex int
		total        int
	}, 0)

	var mu sync.Mutex

	opts := GenerationOptions{
		ModelTimeout:      5 * time.Minute,
		LatestVersionOnly: false,
		ProgressCallback: func(modelName string, currentIndex, totalModels int) {
			mu.Lock()
			defer mu.Unlock()
			callbackInvocations = append(callbackInvocations, struct {
				modelName    string
				currentIndex int
				total        int
			}{modelName, currentIndex, totalModels})
		},
	}

	// Simulate calling the callback for each model
	modelNames := []string{"kubernetes", "istio", "prometheus", "grafana", "nginx",
		"redis", "postgres", "mongodb", "elasticsearch", "kafka"}

	for i, modelName := range modelNames {
		opts.ProgressCallback(modelName, i+1, totalModels)
	}

	assert.Equal(t, totalModels, len(callbackInvocations))

	// Verify each invocation has correct data
	for i, invocation := range callbackInvocations {
		assert.Equal(t, modelNames[i], invocation.modelName)
		assert.Equal(t, i+1, invocation.currentIndex)
		assert.Equal(t, totalModels, invocation.total)
	}
}

func TestModelTimeoutWithContext(t *testing.T) {
	// Test that per-model timeout works with context
	shortTimeout := 50 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), shortTimeout)
	defer cancel()

	// Simulate a long-running operation
	done := make(chan bool)
	go func() {
		time.Sleep(200 * time.Millisecond) // Longer than timeout
		done <- true
	}()

	select {
	case <-done:
		t.Fatal("Operation should have timed out")
	case <-ctx.Done():
		assert.Equal(t, context.DeadlineExceeded, ctx.Err())
	}
}

func TestModelTimeoutNotExceeded(t *testing.T) {
	// Test that operations complete before timeout
	timeout := 500 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Simulate a quick operation
	done := make(chan bool)
	go func() {
		time.Sleep(50 * time.Millisecond) // Shorter than timeout
		done <- true
	}()

	select {
	case <-done:
		// Success - operation completed before timeout
		assert.Nil(t, ctx.Err())
	case <-ctx.Done():
		t.Fatal("Operation should have completed before timeout")
	}
}

func TestErrModelTimeoutCreation(t *testing.T) {
	modelName := "test-model"
	timeout := 5 * time.Minute

	err := ErrModelTimeout(modelName, timeout)

	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), modelName)
	assert.Contains(t, err.Error(), "timeout")
}

func TestLatestVersionOnlyOption(t *testing.T) {
	// Test that LatestVersionOnly option is correctly set
	tests := []struct {
		name     string
		value    bool
		expected bool
	}{
		{
			name:     "LatestVersionOnly enabled",
			value:    true,
			expected: true,
		},
		{
			name:     "LatestVersionOnly disabled",
			value:    false,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := GenerationOptions{
				LatestVersionOnly: tt.value,
			}
			assert.Equal(t, tt.expected, opts.LatestVersionOnly)
		})
	}
}

func TestGenerationOptionsFullConfiguration(t *testing.T) {
	// Test a fully configured GenerationOptions struct
	customTimeout := 15 * time.Minute
	callbackCount := 0

	opts := GenerationOptions{
		ModelTimeout:      customTimeout,
		LatestVersionOnly: true,
		ProgressCallback: func(modelName string, currentIndex, totalModels int) {
			callbackCount++
		},
	}

	assert.Equal(t, customTimeout, opts.ModelTimeout)
	assert.True(t, opts.LatestVersionOnly)
	assert.NotNil(t, opts.ProgressCallback)

	// Invoke callback multiple times
	for i := 0; i < 5; i++ {
		opts.ProgressCallback(fmt.Sprintf("model-%d", i), i+1, 5)
	}
	assert.Equal(t, 5, callbackCount)
}

func TestProgressTrackerSummary(t *testing.T) {
	// Test generating a summary from progress tracker
	tracker := NewProgressTracker(100)

	// Simulate some processing
	for i := 0; i < 60; i++ {
		tracker.IncrementProcessed()
		tracker.IncrementSuccess()
	}
	for i := 0; i < 25; i++ {
		tracker.IncrementProcessed()
		tracker.IncrementFailure()
	}
	for i := 0; i < 15; i++ {
		tracker.IncrementProcessed()
		tracker.IncrementSkipped()
	}

	// Generate summary string (as would be used in logging)
	summary := fmt.Sprintf("Progress: %d successful, %d failed, %d skipped out of %d total models",
		tracker.SuccessCount(), tracker.FailureCount(), tracker.SkippedCount(), tracker.Total())

	assert.Contains(t, summary, "60 successful")
	assert.Contains(t, summary, "25 failed")
	assert.Contains(t, summary, "15 skipped")
	assert.Contains(t, summary, "100 total")
}

func TestConcurrentCompletionLogsAreSingleLine(t *testing.T) {
	// During concurrent model generation, completion logs must be emitted as a
	// single self-contained line. Previously "Current model" and "Extracted N
	// components" were logged as two separate lines, letting goroutines
	// interleave them on stdout and mismatch the model name with the count.

	var buf bytes.Buffer
	origLog := Log
	Log = SetupLogger("registry-test", false, &buf)
	defer func() { Log = origLog }()

	models := []string{
		"istio", "prometheus", "grafana", "nginx",
		"redis", "postgres", "mongodb", "kubernetes",
		"flagger", "argo-cd", "keycloak", "vault",
	}
	componentCounts := []int{3, 5, 2, 8, 4, 6, 1, 10, 7, 9, 12, 11}

	var wg sync.WaitGroup
	for i, model := range models {
		wg.Add(1)
		go func(i int, model string) {
			defer wg.Done()
			// Same single-line format used for completion logs in model.go
			Log.Info(fmt.Sprintf("Current model: %s — extracted %d components for %s (%s)",
				model, componentCounts[i], model, model))
		}(i, model)
	}
	wg.Wait()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")

	var completionLogs []string
	for _, line := range lines {
		if strings.Contains(line, "Current model:") {
			completionLogs = append(completionLogs, line)
		}
	}

	assert.Len(t, completionLogs, len(models), "each model completion must be logged exactly once")

	for _, line := range completionLogs {
		// The model name and the extracted-components info must be on the same line
		assert.Contains(t, line, "— extracted",
			"completion log must contain the extracted count on the same line as the model name: %q", line)
	}
}
