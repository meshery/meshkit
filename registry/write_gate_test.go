package registry

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/meshery/meshkit/generators/models"
	modelv1beta2 "github.com/meshery/schemas/models/v1beta2/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelWriteGate(t *testing.T) {
	t.Run("abandon before begin blocks writing", func(t *testing.T) {
		gate := newModelWriteGate()
		assert.False(t, gate.abandon(), "nothing was writing yet")
		assert.False(t, gate.begin(), "writing must not start after the model was abandoned")
	})

	t.Run("begin before abandon makes the caller wait", func(t *testing.T) {
		gate := newModelWriteGate()
		require.True(t, gate.begin())
		assert.True(t, gate.abandon(), "abandon must report the write in progress")
		select {
		case <-gate.finished():
			t.Fatal("finished must stay open until end is called")
		default:
		}
		gate.end()
		select {
		case <-gate.finished():
		case <-time.After(time.Second):
			t.Fatal("finished must close once end is called")
		}
	})

	t.Run("abandon waits for a concurrent write to end", func(t *testing.T) {
		for range 100 {
			gate := newModelWriteGate()
			var wrote, waited bool
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				if gate.begin() {
					wrote = true
					gate.end()
				}
			}()
			if gate.abandon() {
				<-gate.finished()
				waited = true
				// The write must be complete before abandon's caller moves on.
				assert.True(t, wrote)
			}
			wg.Wait()
			// The goroutine writes only when abandon saw it and waited for it.
			assert.Equal(t, waited, wrote)
		}
	})
}

// fakePackageManager stands in for a registrant's generator. GetPackage blocks
// until release is closed, simulating a slow or hung fetch.
type fakePackageManager struct {
	pkg      fakePackage
	fetching chan<- struct{}
	release  <-chan struct{}
}

func (f fakePackageManager) GetPackage() (models.Package, error) {
	if f.fetching != nil {
		close(f.fetching)
	}
	if f.release != nil {
		<-f.release
	}
	return f.pkg, nil
}

type fakePackage struct {
	kinds     []string
	generated chan<- struct{}
	model     *modelv1beta2.ModelDefinition
}

func (p fakePackage) GenerateComponents(string) ([]component.ComponentDefinition, error) {
	if p.generated != nil {
		defer close(p.generated)
	}
	comps := make([]component.ComponentDefinition, 0, len(p.kinds))
	for _, kind := range p.kinds {
		comp := component.ComponentDefinition{
			Component: component.Component{Kind: kind, Schema: `{}`},
		}
		if p.model != nil {
			modelCopy := *p.model
			comp.Model = &modelCopy
		}
		comps = append(comps, comp)
	}
	return comps, nil
}

func (fakePackage) GetVersion() string   { return "v1.0.0" }
func (fakePackage) GetSourceURL() string { return "https://example.invalid/fake" }
func (fakePackage) GetName() string      { return "fake" }

// setupFakeGeneration prepares InvokeGenerationFromSheetWithOptions for a
// single "github" model served by pm, logging to logs (discarded when nil). It
// returns a function that runs the generation and the directory the model is
// written to.
func setupFakeGeneration(t *testing.T, pm models.PackageManager, timeout time.Duration, logs io.Writer) (func() error, string) {
	t.Helper()

	previousLog, previousLogError, previousGenerator := Log, LogError, newGenerator
	previousRegistrants := RegistrantToModelsMap
	if logs == nil {
		logs = io.Discard
	}
	Log = SetupLogger("write-gate-test", false, logs)
	LogError = Log
	newGenerator = func(string, string, string) (models.PackageManager, error) { return pm, nil }
	// Mark the model and its component as already listed in the sheet so the
	// run does not try to append them to a spreadsheet.
	RegistrantToModelsMap = map[string]map[string]bool{"github": {"fake": true}}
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
		"github,Fake,fake,https://example.invalid/fake,true\n")
	write("Components.csv", ",,,,\n"+
		"registrant,model,component,schema,capabilities\n"+
		"github,fake,Widget,{},[]\n")
	modelCSV, componentCSV, relationshipCSV, err := GetCsv(inputDir)
	require.NoError(t, err)

	opts := DefaultGenerationOptions()
	opts.ModelTimeout = timeout
	run := func() error {
		var wg sync.WaitGroup
		return InvokeGenerationFromSheetWithOptions(
			&wg, outputDir, 0, 0, "", "fake", modelCSV, componentCSV, "",
			relationshipCSV, 0, nil, opts,
		)
	}
	return run, filepath.Join(outputDir, "fake")
}

// Regression test for meshery/meshkit#1203: a model that times out while its
// package is being fetched must not write anything once generation returns.
func TestTimedOutModelWritesNothingAfterReturn(t *testing.T) {
	fetching := make(chan struct{})
	release := make(chan struct{})
	generated := make(chan struct{})
	pm := fakePackageManager{
		pkg:      fakePackage{kinds: []string{"Widget"}, generated: generated},
		fetching: fetching,
		release:  release,
	}

	run, modelDir := setupFakeGeneration(t, pm, 50*time.Millisecond, nil)
	done := make(chan error, 1)
	go func() { done <- run() }()

	<-fetching
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("generation should return once the model times out, without waiting for the fetch")
	}
	assert.NoDirExists(t, modelDir, "nothing should be written for a model that timed out")

	// Let the abandoned fetch finish, as a slow source eventually does.
	close(release)
	<-generated
	assert.Never(t, func() bool {
		_, err := os.Stat(modelDir)
		return err == nil
	}, 500*time.Millisecond, 10*time.Millisecond, "a timed-out model must not write after generation returned")
}

// A model that finishes within its timeout must still be written in full, and
// before generation returns.
func TestModelWithinTimeoutIsWrittenBeforeReturn(t *testing.T) {
	kinds := []string{"Widget", "Gadget", "Gizmo"}
	run, modelDir := setupFakeGeneration(t, fakePackageManager{pkg: fakePackage{kinds: kinds}}, time.Minute, nil)
	require.NoError(t, run())

	require.FileExists(t, filepath.Join(modelDir, "v1.0.0", "v1.0.0", "model.json"))
	for _, kind := range kinds {
		require.FileExists(t, filepath.Join(modelDir, "v1.0.0", "v1.0.0", "components", kind+".json"))
	}
}
