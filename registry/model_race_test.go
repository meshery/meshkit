package registry

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/meshery/meshkit/generators/models"
	"github.com/stretchr/testify/require"
)

// Regression test for meshery/meshkit#1534: InvokeGenerationFromSheetWithOptions
// previously incremented and decremented an unused totalAvailableModels int
// across the caller goroutine and concurrent worker goroutines without
// synchronization. Running multiple already-existing models exercises both
// paths concurrently so `go test -race` catches any regression.
func TestInvokeGenerationFromSheetWithOptions_ConcurrentExistingModels(t *testing.T) {
	previousLog, previousLogError, previousGenerator := Log, LogError, newGenerator
	previousRegistrants := RegistrantToModelsMap
	Log = SetupLogger("model-race-test", false, io.Discard)
	LogError = Log
	newGenerator = func(string, string, string) (models.PackageManager, error) {
		return fakePackageManager{
			pkg: fakePackage{kinds: []string{"Widget"}},
		}, nil
	}
	RegistrantToModelsMap = map[string]map[string]bool{
		"github": {
			"fake-a": true,
			"fake-b": true,
		},
	}
	t.Cleanup(func() {
		Log, LogError, newGenerator = previousLog, previousLogError, previousGenerator
		RegistrantToModelsMap = previousRegistrants
	})

	inputDir := t.TempDir()
	outputDir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(inputDir, name), []byte(content), 0o600))
	}
	write("Models.csv", ",,,,\n"+
		"registrant,modelDisplayName,model,sourceURL,publishToRegistry\n"+
		"github,Fake A,fake-a,https://example.invalid/fake-a,true\n"+
		"github,Fake B,fake-b,https://example.invalid/fake-b,true\n")
	write("Components.csv", ",,,,\n"+
		"registrant,model,component,schema,capabilities\n"+
		"github,fake-a,Widget,{},[]\n"+
		"github,fake-b,Widget,{},[]\n")
	modelCSV, componentCSV, relationshipCSV, err := GetCsv(inputDir)
	require.NoError(t, err)

	opts := DefaultGenerationOptions()
	opts.ModelTimeout = time.Minute
	opts.LatestVersionOnly = true
	opts.SkipRelationships = true

	// First pass creates model.json for both models.
	var wg sync.WaitGroup
	require.NoError(t, InvokeGenerationFromSheetWithOptions(
		&wg, outputDir, 0, 0, "", "", modelCSV, componentCSV, "",
		relationshipCSV, 0, nil, opts,
	))

	// Second pass hits the alreadyExist branch concurrently across workers.
	var wg2 sync.WaitGroup
	require.NoError(t, InvokeGenerationFromSheetWithOptions(
		&wg2, outputDir, 0, 0, "", "", modelCSV, componentCSV, "",
		relationshipCSV, 0, nil, opts,
	))
}
