//go:build linux || darwin

package registry

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/meshery/meshkit/encoding"
	_model "github.com/meshery/schemas/models/v1beta1/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockedBuffer is a bytes.Buffer safe for concurrent writers and readers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A model whose timeout fires after it has started writing must be waited for:
// generation does not return until the write finishes, the model is left
// complete on disk, and it is reported by its actual outcome, not as a timeout.
//
// model.json is pre-created as a FIFO so the write phase blocks on it. Writing
// a model first reads back any existing model.json and then writes the new one;
// each step blocks on the FIFO until the test opens its other end, so the test
// decides when the in-progress write may finish. The deadline is fired by the
// test, only after the write phase has started, so the ordering does not
// depend on wall-clock timing.
func TestTimeoutDuringWriteWaitsAndReportsActualOutcome(t *testing.T) {
	kinds := []string{"Widget", "Gadget"}
	pm := fakePackageManager{pkg: fakePackage{kinds: kinds}}

	// Replace the per-model timer with a deadline the test fires itself.
	fireDeadline := make(chan context.CancelFunc, 1)
	previousDeadline := newModelDeadline
	newModelDeadline = func(time.Duration) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		fireDeadline <- cancel
		return ctx, cancel
	}
	t.Cleanup(func() { newModelDeadline = previousDeadline })

	logs := &lockedBuffer{}
	run, modelDir := setupFakeGeneration(t, pm, time.Minute, logs)
	versionDir := filepath.Join(modelDir, "v1.0.0", "v1.0.0")
	require.NoError(t, os.MkdirAll(versionDir, 0o755))
	modelJSON := filepath.Join(versionDir, "model.json")
	require.NoError(t, syscall.Mkfifo(modelJSON, 0o600))

	done := make(chan error, 1)
	go func() { done <- run() }()

	// Wait for the write phase to start. A non-blocking write-only open of a
	// FIFO fails until a reader has it open, so it succeeds only once the
	// generator is reading model.json back. Holding this end open keeps that
	// read, and so the write phase, blocked.
	var w *os.File
	require.Eventually(t, func() bool {
		f, err := os.OpenFile(modelJSON, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false
		}
		w = f
		return true
	}, 10*time.Second, 5*time.Millisecond, "the model should start writing")

	// Fire the deadline while the write is blocked, and wait for generation to
	// notice it.
	(<-fireDeadline)()
	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), "reached while writing definitions, waiting for writes to finish")
	}, 10*time.Second, 5*time.Millisecond, "the timeout should fire while the model is being written")
	select {
	case err := <-done:
		t.Fatalf("generation returned (err: %v) while the model was still being written", err)
	default:
	}

	// Let the read-back finish with empty content, so the model is treated as
	// new and written in full.
	require.NoError(t, w.Close())

	// Receive the new model definition the generator writes to model.json.
	r, err := os.Open(modelJSON)
	require.NoError(t, err)
	written, err := io.ReadAll(r)
	require.NoError(t, r.Close())
	require.NoError(t, err)

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("generation should return once the in-progress write finishes")
	}

	var modelDef _model.ModelDefinition
	require.NoError(t, encoding.Unmarshal(written, &modelDef), "model.json must receive a complete model definition")
	assert.Equal(t, "fake", modelDef.Name)
	for _, kind := range kinds {
		assert.FileExists(t, filepath.Join(versionDir, "components", kind+".json"))
	}

	// The run summary counts the model by its actual result.
	out := logs.String()
	assert.Contains(t, out, "Progress: 1 successful, 0 failed, 0 skipped out of 1 total models")
	assert.NotContains(t, out, "TIMEOUT")
}
