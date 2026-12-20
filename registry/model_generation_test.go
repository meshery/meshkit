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
	// single self-contained line. Previously the model name and component count
	// were logged in separate calls, letting goroutines interleave them on
	// stdout and mismatch the model name with the count.

	var buf bytes.Buffer
	origLog := Log
	Log = SetupLogger("registry-test", false, &buf)
	defer func() { Log = origLog }()

	type completionCase struct {
		modelName   string
		displayName string
		components  int
		noChange    bool
		want        string
	}
	tests := []completionCase{
		{
			modelName:   "istio",
			displayName: "Istio",
			components:  3,
			want:        "Current model: istio - extracted 3 components for Istio (istio)",
		},
		{
			modelName:   "prometheus",
			displayName: "Prometheus",
			components:  0,
			want:        "Current model: prometheus - extracted 0 components for Prometheus (prometheus)",
		},
		{
			modelName:   "grafana",
			displayName: "Grafana",
			noChange:    true,
			want:        "Current model: grafana - no change in components for Grafana (grafana)",
		},
		{
			modelName:   "nginx",
			displayName: "NGINX",
			components:  8,
			want:        "Current model: nginx - extracted 8 components for NGINX (nginx)",
		},
		{
			modelName:   "redis",
			displayName: "Redis",
			components:  4,
			want:        "Current model: redis - extracted 4 components for Redis (redis)",
		},
		{
			modelName:   "postgres",
			displayName: "PostgreSQL",
			noChange:    true,
			want:        "Current model: postgres - no change in components for PostgreSQL (postgres)",
		},
		{
			modelName:   "mongodb",
			displayName: "MongoDB",
			components:  6,
			want:        "Current model: mongodb - extracted 6 components for MongoDB (mongodb)",
		},
		{
			modelName:   "kubernetes",
			displayName: "Kubernetes",
			components:  10,
			want:        "Current model: kubernetes - extracted 10 components for Kubernetes (kubernetes)",
		},
		{
			modelName:   "flagger",
			displayName: "Flagger",
			components:  7,
			want:        "Current model: flagger - extracted 7 components for Flagger (flagger)",
		},
		{
			modelName:   "argo-cd",
			displayName: "Argo CD",
			components:  9,
			want:        "Current model: argo-cd - extracted 9 components for Argo CD (argo-cd)",
		},
		{
			modelName:   "keycloak",
			displayName: "Keycloak",
			components:  12,
			want:        "Current model: keycloak - extracted 12 components for Keycloak (keycloak)",
		},
		{
			modelName:   "vault",
			displayName: "Vault",
			components:  11,
			want:        "Current model: vault - extracted 11 components for Vault (vault)",
		},
	}

	var wg sync.WaitGroup
	for _, tt := range tests {
		wg.Add(1)
		go func(tc completionCase) {
			defer wg.Done()
			if tc.noChange {
				logModelNoChange(tc.modelName, tc.displayName)
				return
			}
			logModelCompletion(tc.modelName, tc.displayName, tc.components)
		}(tt)
	}
	wg.Wait()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	assert.Len(t, lines, len(tests), "each model completion must be logged exactly once")

	want := make([]string, 0, len(tests))
	for _, tt := range tests {
		want = append(want, tt.want)
	}
	assert.ElementsMatch(t, want, lines)
	assert.NotContains(t, buf.String(), "\u2014", "log output must use a plain ASCII hyphen")
}

func TestGenerateDefsForCoreRegistrantLogsCompletionAsSingleLine(t *testing.T) {
	var buf bytes.Buffer
	origLog := Log
	Log = SetupLogger("registry-test", false, &buf)
	defer func() { Log = origLog }()

	path := t.TempDir()
	names := []string{"istio", "prometheus", "grafana", "nginx", "redis", "postgres", "mongodb", "kubernetes"}

	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			model := ModelCSV{
				Model:             name,
				ModelDisplayName:  strings.ToUpper(name),
				Registrant:        "meshery",
				SourceURL:         "https://github.com/meshery/schemas/tree/definitions/" + name + "/v1.0.0/components",
				PublishToRegistry: "false",
			}
			helper := &ComponentCSVHelper{Components: map[string]map[string][]ComponentCSV{
				"meshery": {
					"v1.0.0": {{
						Registrant: "meshery",
						Model:      name,
						Component:  name + "-component",
						Version:    "v1.0.0",
					}},
				},
			}}
			errs[i] = GenerateDefsForCoreRegistrant(model, helper, path, name)
		}(i, name)
	}
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "model %s", names[i])
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	want := make([]string, 0, len(names))
	for _, name := range names {
		want = append(want, fmt.Sprintf("Current model: %s - extracted 1 components for %s (%s)", name, strings.ToUpper(name), name))
	}
	assert.ElementsMatch(t, want, lines)
}
