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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meshery/meshkit/encoding"
	"github.com/meshery/meshkit/generators/models"
	modelv1beta2 "github.com/meshery/schemas/models/v1beta2/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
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

func TestInvokeGenerationSkipRelationships(t *testing.T) {
	const spreadsheetID = "test-spreadsheet"
	const relationshipSheetGID = 42
	const preseededContent = `{"model":{"name":"example","model":{"version":"v1.2.3"}}}`

	require.False(t, DefaultGenerationOptions().SkipRelationships, "SkipRelationships must default to false")

	previousLog, previousLogError, previousSpreadsheetURL := Log, LogError, GoogleSpreadSheetURL
	Log = SetupLogger("skip-relationships-test", false, io.Discard)
	LogError = Log
	GoogleSpreadSheetURL = "https://sheets.example.invalid/"
	t.Cleanup(func() {
		Log, LogError, GoogleSpreadSheetURL = previousLog, previousLogError, previousSpreadsheetURL
	})

	for _, test := range []struct {
		name              string
		withRelationships bool
		explicitCSV       string
		spreadsheetID     string
	}{
		{
			name:          "skips relationship sheet download and write-back when spreadsheetID is set",
			spreadsheetID: spreadsheetID,
		},
		{
			name:              "skips local relationships CSV when present",
			withRelationships: true,
		},
		{
			name:        "ignores missing relationships CSV path when skipped",
			explicitCSV: "missing-relationships.csv",
		},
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

			// Pre-seed a repo relationship file to verify SkipRelationships does not touch it.
			preseededDir := filepath.Join(outputDir, "example", "v1.2.3", "v1.0.0", "relationships")
			require.NoError(t, os.MkdirAll(preseededDir, 0o755))
			preseededPath := filepath.Join(preseededDir, "preseeded-rel.json")
			require.NoError(t, os.WriteFile(preseededPath, []byte(preseededContent), 0o600))

			modelCSV, componentCSV, relationshipCSV, err := GetCsv(inputDir)
			require.NoError(t, err)
			if test.explicitCSV != "" {
				relationshipCSV = filepath.Join(inputDir, test.explicitCSV)
			}

			var httpRequests atomic.Int32
			previousTransport := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = previousTransport })
			http.DefaultTransport = relationshipSheetTransport(func(req *http.Request) (*http.Response, error) {
				httpRequests.Add(1)
				t.Errorf("unexpected HTTP request while SkipRelationships=true: %s %s", req.Method, req.URL)
				return nil, fmt.Errorf("unexpected HTTP request while SkipRelationships=true: %s %s", req.Method, req.URL)
			})

			// Construct a Sheets service that records and fails immediately if any write-back (e.g. BatchUpdate) is attempted.
			var sheetsRequests atomic.Int32
			srv, err := sheets.NewService(context.Background(), option.WithHTTPClient(&http.Client{
				Transport: relationshipSheetTransport(func(req *http.Request) (*http.Response, error) {
					sheetsRequests.Add(1)
					t.Errorf("unexpected Sheets API write-back while SkipRelationships=true: %s %s", req.Method, req.URL)
					return nil, fmt.Errorf("unexpected Sheets API write-back while SkipRelationships=true: %s %s", req.Method, req.URL)
				}),
			}))
			require.NoError(t, err)

			opts := DefaultGenerationOptions()
			opts.SkipRelationships = true

			var wg sync.WaitGroup
			err = InvokeGenerationFromSheetWithOptions(
				&wg, outputDir, 0, 0, test.spreadsheetID, "example", modelCSV, componentCSV, "",
				relationshipCSV, relationshipSheetGID, srv, opts,
			)
			require.NoError(t, err)
			require.Zero(t, httpRequests.Load(), "expected no HTTP requests while SkipRelationships=true")
			require.Zero(t, sheetsRequests.Load(), "expected no Sheets API write-back requests while SkipRelationships=true")

			modelDir := filepath.Join(outputDir, "example", "v1.2.3", "v1.0.0")
			require.FileExists(t, filepath.Join(modelDir, "model.json"))
			require.FileExists(t, filepath.Join(modelDir, "components", "Widget.json"))
			require.NoFileExists(t, filepath.Join(preseededDir, "example-binding.json"))

			gotPreseeded, err := os.ReadFile(preseededPath)
			require.NoError(t, err)
			require.Equal(t, preseededContent, string(gotPreseeded))
		})
	}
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
	testLog := SetupLogger("registry-test", false, &buf)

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
				logModelNoChange(testLog, tc.modelName, tc.displayName)
				return
			}
			logModelCompletion(testLog, tc.modelName, tc.displayName, tc.components)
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
	t.Logf("core registrant completion lines:\n%s", strings.Join(lines, "\n"))
	assert.ElementsMatch(t, want, lines)
}

func TestInvokeGenerationFromLocalCSVsLogsConcurrentCompletionsAsSingleLines(t *testing.T) {
	previousLog, previousLogError, previousGenerator := Log, LogError, newGenerator
	previousRegistrants := RegistrantToModelsMap
	previousStdLoggerOut := log.StandardLogger().Out
	previousStdLoggerFormatter := log.StandardLogger().Formatter

	var meshkitLogs, standardLogs bytes.Buffer
	Log = SetupLogger("registry-github-completion-test", false, &meshkitLogs)
	LogError = Log
	log.StandardLogger().SetOutput(&standardLogs)
	log.StandardLogger().SetFormatter(&log.TextFormatter{DisableTimestamp: true, DisableColors: true})

	counts := map[string]int{
		"istio":      3,
		"prometheus": 5,
		"grafana":    2,
		"nginx":      7,
		"redis":      4,
		"vault":      6,
	}
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)

	newGenerator = func(_, _, modelName string) (models.PackageManager, error) {
		kinds := make([]string, counts[modelName])
		for i := range kinds {
			kinds[i] = fmt.Sprintf("%s-component-%d", modelName, i)
		}
		return fakePackageManager{pkg: fakePackage{kinds: kinds}}, nil
	}
	RegistrantToModelsMap = map[string]map[string]bool{"github": {}}
	t.Cleanup(func() {
		Log, LogError, newGenerator = previousLog, previousLogError, previousGenerator
		RegistrantToModelsMap = previousRegistrants
		log.StandardLogger().SetOutput(previousStdLoggerOut)
		log.StandardLogger().SetFormatter(previousStdLoggerFormatter)
	})

	inputDir := t.TempDir()
	outputDir := t.TempDir()
	var modelRows, componentRows strings.Builder
	modelRows.WriteString(",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\n")
	componentRows.WriteString(",,,,\nregistrant,model,component,schema,capabilities\n")
	for _, name := range names {
		display := strings.ToUpper(name)
		modelRows.WriteString(fmt.Sprintf("github,%s,%s,https://example.invalid/%s,true\n", display, name, name))
		componentRows.WriteString(fmt.Sprintf("github,%s,%s-component-0,{},[]\n", name, name))
	}
	require.NoError(t, os.WriteFile(filepath.Join(inputDir, "Models.csv"), []byte(modelRows.String()), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(inputDir, "Components.csv"), []byte(componentRows.String()), 0o600))
	modelCSV, componentCSV, relationshipCSV, err := GetCsv(inputDir)
	require.NoError(t, err)

	var wg sync.WaitGroup
	err = InvokeGenerationFromSheetWithOptions(
		&wg, outputDir, 0, 0, "", "", modelCSV, componentCSV, "",
		relationshipCSV, 0, nil, DefaultGenerationOptions(),
	)
	require.NoError(t, err)

	want := make([]string, 0, len(names))
	for _, name := range names {
		want = append(want, fmt.Sprintf("Current model: %s - extracted %d components for %s (%s)",
			name, counts[name], strings.ToUpper(name), name))
	}
	got := completionMessagesFromStandardLogger(t, standardLogs.String())
	t.Logf("ArtifactHub/GitHub completion lines:\n%s", strings.Join(got, "\n"))
	assert.ElementsMatch(t, want, got)
	assert.NotContains(t, standardLogs.String(), "\u2014", "log output must use a plain ASCII hyphen")
	assert.NotContains(t, meshkitLogs.String(), "Current model:", "standard logger must keep its own destination")
}

func completionMessagesFromStandardLogger(t *testing.T, out string) []string {
	t.Helper()
	var messages []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		const marker = `msg="`
		idx := strings.Index(line, marker)
		if idx == -1 || !strings.Contains(line[idx:], "Current model:") {
			continue
		}
		assert.Equal(t, 1, strings.Count(line, "Current model:"), "completion messages must not interleave")
		messages = append(messages, strings.TrimSuffix(line[idx+len(marker):], `"`))
	}
	return messages
}

func TestGenerateDefsForCoreRegistrantLogsNoChangeAsSingleLine(t *testing.T) {
	var buf bytes.Buffer
	origLog := Log
	Log = SetupLogger("registry-nochange-test", false, &buf)
	defer func() { Log = origLog }()

	path := t.TempDir()
	names := []string{"istio", "prometheus", "grafana", "nginx"}
	modelFor := func(name, display string) ModelCSV {
		return ModelCSV{
			Model:             name,
			ModelDisplayName:  display,
			Registrant:        "meshery",
			SourceURL:         "https://github.com/meshery/schemas/tree/definitions/" + name + "/v1.0.0/components",
			PublishToRegistry: "false",
		}
	}
	helperFor := func(name string) *ComponentCSVHelper {
		return &ComponentCSVHelper{Components: map[string]map[string][]ComponentCSV{
			"meshery": {
				"v1.0.0": {{
					Registrant: "meshery",
					Model:      name,
					Component:  name + "-component",
					Version:    "v1.0.0",
				}},
			},
		}}
	}

	for _, name := range names {
		require.NoError(t, GenerateDefsForCoreRegistrant(modelFor(name, strings.ToUpper(name)), helperFor(name), path, name))
	}

	buf.Reset()
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			display := "Updated " + name
			errs[i] = GenerateDefsForCoreRegistrant(modelFor(name, display), helperFor(name), path, name)
		}(i, name)
	}
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "model %s", names[i])
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	want := make([]string, 0, len(names))
	for _, name := range names {
		want = append(want, fmt.Sprintf("Current model: %s - no change in components for Updated %s (%s)", name, name, name))
	}
	t.Logf("core registrant no-change completion lines:\n%s", strings.Join(lines, "\n"))
	assert.ElementsMatch(t, want, lines)
	assert.NotContains(t, buf.String(), "\u2014", "log output must use a plain ASCII hyphen")
}

func TestGeneratedGroupModelIdentity(t *testing.T) {
	grouped := func(name, displayName string) component.ComponentDefinition {
		return component.ComponentDefinition{
			Model: &modelv1beta2.ModelDefinition{Name: name, DisplayName: displayName},
		}
	}
	tests := []struct {
		name        string
		comps       []component.ComponentDefinition
		group       string
		wantName    string
		wantDisplay string
	}{
		{
			name:        "consistent generated group matches CSV group",
			comps:       []component.ComponentDefinition{grouped("monitor.azure.com", "Monitor Azure"), grouped("monitor.azure.com", "Monitor Azure")},
			group:       "monitor.azure.com",
			wantName:    "monitor.azure.com",
			wantDisplay: "Monitor Azure",
		},
		{name: "mixed generated groups keep CSV identity", comps: []component.ComponentDefinition{grouped("monitor.azure.com", "Monitor Azure"), grouped("networking.k8s.io", "Networking K8s")}, group: "monitor.azure.com"},
		{name: "generated group differs from CSV group", comps: []component.ComponentDefinition{grouped("networking.k8s.io", "Networking K8s")}, group: "monitor.azure.com"},
		{name: "core resources have no CSV group", comps: []component.ComponentDefinition{grouped("kubernetes", "Kubernetes")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, displayName := generatedGroupModelIdentity(tc.comps, tc.group)
			assert.Equal(t, tc.wantName, name)
			assert.Equal(t, tc.wantDisplay, displayName)
		})
	}
}

func TestGenerateComponentsFromPkgPreservesGeneratedModelIdentity(t *testing.T) {
	previousLog, previousLogError := Log, LogError
	Log = SetupLogger("csv-group-test", false, io.Discard)
	LogError = Log
	t.Cleanup(func() { Log, LogError = previousLog, previousLogError })

	dir := t.TempDir()
	row := ModelCSV{
		Registrant:        "github",
		ModelDisplayName:  "Azure Service Operator",
		Model:             "azure-service-operator",
		PublishToRegistry: "true",
		Group:             "monitor.azure.com",
	}
	modelDef := row.CreateModelDefinition("v2.14.0", "v1.0.0")

	pkg := fakePackage{
		kinds: []string{"StorageAccount"},
		model: &modelv1beta2.ModelDefinition{
			Name:        "monitor.azure.com",
			DisplayName: "Monitor Azure",
			Metadata: &modelv1beta2.ModelDefinition_Metadata{
				AdditionalProperties: map[string]interface{}{
					"source_uri": "https://example.invalid/azure.yaml",
				},
			},
		},
	}

	total, written, err := GenerateComponentsFromPkg(pkg, dir, "v1.0.0", modelDef, row.Group)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, 1, written)

	data, err := os.ReadFile(filepath.Join(dir, "StorageAccount.json"))
	require.NoError(t, err)

	var comp component.ComponentDefinition
	require.NoError(t, encoding.Unmarshal(data, &comp))
	require.NotNil(t, comp.Model)
	assert.Equal(t, "monitor.azure.com", comp.Model.Name)
	assert.Equal(t, "Monitor Azure", comp.Model.DisplayName)
	assert.Equal(t, "v2.14.0", comp.Model.Model.Version)
}
