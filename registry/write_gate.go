package registry

import "sync"

// modelWriteGate keeps a timed-out model from writing to the registry
// directory after InvokeGenerationFromSheetWithOptions has given up on it.
//
// Generation of a model has two phases. Fetching the package and generating
// its components (GetPackage / GenerateComponents) is slow, network-bound and
// takes no context, so a hung fetch cannot be interrupted and must not be
// waited on. Writing the generated definitions is local and short. The gate
// separates the two:
//
//   - The generating goroutine calls begin() before its first write. If the
//     model has already timed out, begin() reports false and the goroutine
//     returns without touching the filesystem.
//   - On timeout the waiting goroutine calls abandon(). If writing has not
//     started, it never will. If it has, abandon() reports true and the
//     caller waits on finished() so the model is never left half-written
//     once the function returns.
type modelWriteGate struct {
	mu        sync.Mutex
	abandoned bool
	started   bool
	done      chan struct{}
}

func newModelWriteGate() *modelWriteGate {
	return &modelWriteGate{done: make(chan struct{})}
}

// begin reserves the write phase. It returns false if the model was already
// abandoned, in which case the caller must not write anything. When it returns
// true the caller must call end() once it has finished writing.
func (g *modelWriteGate) begin() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.abandoned {
		return false
	}
	g.started = true
	return true
}

// end marks the write phase as finished. It must be called exactly once, and
// only after begin() returned true.
func (g *modelWriteGate) end() {
	close(g.done)
}

// abandon stops any write phase that has not yet started. It returns true if
// writing is already under way, in which case the caller must wait on
// finished() before returning.
func (g *modelWriteGate) abandon() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.abandoned = true
	return g.started
}

// finished is closed once a started write phase has ended.
func (g *modelWriteGate) finished() <-chan struct{} {
	return g.done
}
