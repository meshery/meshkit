package registry

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/generators/models"
	csvUtils "github.com/meshery/meshkit/utils/csv"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta3/component"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

func resetSpreadsheetGlobals(t *testing.T, modelBatch, compBatch int) {
	t.Helper()
	prevModelsMap := RegistrantToModelsMap
	prevCompsMap := RegistrantToModelsToComponentsMap
	prevModelBatch := modelBatchSize
	prevCompBatch := compBatchSize
	prevLog := Log
	prevStatFn := statCSVFileFn
	prevWriteFn := writeCSVFileFn
	prevTruncateFn := truncateCSVFileFn
	prevAppendFn := appendSheetFn
	prevBackoff := appendRetryBackoff
	prevNowFn := nowFn
	prevNewRetryTimerFn := newRetryTimerFn

	RegistrantToModelsMap = make(map[string]map[string]bool)
	RegistrantToModelsToComponentsMap = make(map[string]map[string]map[string]bool)
	modelBatchSize = modelBatch
	compBatchSize = compBatch

	t.Cleanup(func() {
		RegistrantToModelsMap = prevModelsMap
		RegistrantToModelsToComponentsMap = prevCompsMap
		modelBatchSize = prevModelBatch
		compBatchSize = prevCompBatch
		Log = prevLog
		statCSVFileFn = prevStatFn
		writeCSVFileFn = prevWriteFn
		truncateCSVFileFn = prevTruncateFn
		appendSheetFn = prevAppendFn
		appendRetryBackoff = prevBackoff
		nowFn = prevNowFn
		newRetryTimerFn = prevNewRetryTimerFn
	})
}

func makeComponentDef(kind string) component.ComponentDefinition {
	var def component.ComponentDefinition
	def.Component.Kind = kind
	return def
}

func readAllCSVRows(t *testing.T, path string) [][]string {
	t.Helper()
	file, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()

	rows, err := csv.NewReader(file).ReadAll()
	require.NoError(t, err)
	return rows
}

func newTestSheetsService(t *testing.T, handler http.HandlerFunc) *sheets.Service {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	srv, err := sheets.NewService(
		context.Background(),
		option.WithHTTPClient(server.Client()),
		option.WithEndpoint(server.URL),
		option.WithoutAuthentication(),
	)
	require.NoError(t, err)
	return srv
}

func TestAddEntriesInModelUpdateList(t *testing.T) {
	resetSpreadsheetGlobals(t, 100, 100)

	m1 := &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"}
	m2 := &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio"}
	dup := &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"}

	var list []*ModelCSV
	list = addEntriesInModelUpdateList(nil, list)
	assert.Empty(t, list)

	list = addEntriesInModelUpdateList(m1, list)
	list = addEntriesInModelUpdateList(m2, list)
	list = addEntriesInModelUpdateList(dup, list)

	require.Len(t, list, 2)
	assert.Equal(t, "kubernetes", list[0].Model)
	assert.Equal(t, "istio", list[1].Model)
	assert.False(t, RegistrantToModelsMap["meshery"]["kubernetes"], "pending queueing must not mark model persisted")
	assert.False(t, RegistrantToModelsMap["meshery"]["istio"], "pending queueing must not mark model persisted")
	assert.Equal(t, 100, modelBatchSize)
}

func TestProcessModelToModelsMap(t *testing.T) {
	resetSpreadsheetGlobals(t, 100, 100)

	ProcessModelToModelsMap([]ModelCSV{
		{Registrant: "meshery", Model: "kubernetes"},
		{Registrant: "", Model: ""},
	})

	assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"])
	assert.False(t, RegistrantToModelsMap[""][""], "empty registrant and model must be ignored")

	var list []*ModelCSV
	list = addEntriesInModelUpdateList(&ModelCSV{Registrant: "meshery", Model: "kubernetes"}, list)
	list = addEntriesInModelUpdateList(&ModelCSV{Registrant: "meshery", Model: "istio"}, list)
	require.Len(t, list, 1)
	assert.Equal(t, "istio", list[0].Model)
}

func TestProcessModelMapsPreserveIdentitiesAcrossFilteredInputs(t *testing.T) {
	resetSpreadsheetGlobals(t, 100, 100)

	RegistrantToModelsMap["meshery"] = map[string]bool{"kubernetes": true}
	RegistrantToModelsToComponentsMap["meshery"] = map[string]map[string]bool{
		"kubernetes": {"Pod": true},
	}

	ProcessModelToModelsMap([]ModelCSV{{Registrant: "meshery", Model: "istio"}})
	ProcessModelToComponentsMap(map[string]map[string][]ComponentCSV{
		"meshery": {
			"istio": {{Component: "VirtualService"}},
		},
	})

	assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"])
	assert.True(t, RegistrantToModelsMap["meshery"]["istio"])
	assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["kubernetes"]["Pod"])
	assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["istio"]["VirtualService"])
}

func TestAddEntriesInCompUpdateList(t *testing.T) {
	resetSpreadsheetGlobals(t, 100, 100)

	model := &ModelCSV{Registrant: "artifacthub", Model: "argo-cd"}
	comps := []component.ComponentDefinition{
		makeComponentDef("Application"),
		makeComponentDef("AppProject"),
		makeComponentDef("Application"),
	}

	got := addEntriesInCompUpdateList(model, comps, nil)
	require.Len(t, got, 2)
	assert.Equal(t, "Application", got[0].Component)
	assert.Equal(t, "AppProject", got[1].Component)
	assert.False(t, RegistrantToModelsToComponentsMap["artifacthub"]["argo-cd"]["Application"], "pending queueing must not mark component persisted")
	assert.False(t, RegistrantToModelsToComponentsMap["artifacthub"]["argo-cd"]["AppProject"], "pending queueing must not mark component persisted")
	assert.Equal(t, 100, compBatchSize)
}

func TestAppendSheet(t *testing.T) {
	t.Run("no variadic csvPaths with empty values does not panic", func(t *testing.T) {
		require.NoError(t, appendSheet(nil, "", "sheet-1", ModelsSheetAppendRange, nil))
	})

	t.Run("local csvPath with empty values skips file creation", func(t *testing.T) {
		csvPath := filepath.Join(t.TempDir(), "Models.csv")
		require.NoError(t, appendSheet(nil, "", "", ModelsSheetAppendRange, nil, csvPath))
		_, err := os.Stat(csvPath)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("no variadic csvPaths with nil service returns error", func(t *testing.T) {
		err := appendSheet(nil, "", "sheet-1", ModelsSheetAppendRange, [][]interface{}{{"meshery", "k8s"}})
		require.Error(t, err)
		assert.Equal(t, ErrAppendToSheetCode, meshkiterrors.GetCode(err))
		assert.True(t, isNonRetryableAppendError(err), "missing Sheets service must not be retried")
	})

	t.Run("no variadic csvPaths appends to remote sheets service", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		err := updateModelsSheet(srv, "", "sheet-1", []*ModelCSV{
			{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"},
		}, "")
		require.NoError(t, err)

		mu.Lock()
		defer mu.Unlock()
		require.Len(t, paths, 1)
		assert.Contains(t, paths[0], ModelsSheetAppendRange)
	})
}

func TestVerifyandUpdateSpreadsheetLocalCSVs(t *testing.T) {
	resetSpreadsheetGlobals(t, 2, 1)
	Log = nil

	dir := t.TempDir()
	modelCSVPath := filepath.Join(dir, "Models.csv")
	compCSVPath := filepath.Join(dir, "Components.csv")

	ch := make(chan SpreadsheetData, 4)
	var wg sync.WaitGroup
	wg.Add(1)
	go VerifyandUpdateSpreadsheet("", &wg, nil, ch, "", modelCSVPath, compCSVPath)

	// Send three distinct models under the same registrant.
	// compBatchSize=1 triggers a component flush after the first item while
	// modelBatchSize=2 has not flushed yet, ensuring pending model entries are kept.
	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"},
		Components: []component.ComponentDefinition{makeComponentDef("Pod"), makeComponentDef("Service")},
	}
	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio"},
		Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
	}
	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "linkerd", ModelDisplayName: "Linkerd"},
		Components: []component.ComponentDefinition{makeComponentDef("ServiceProfile")},
	}
	// Duplicate model and component should be skipped without duplicating rows.
	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio"},
		Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
	}
	close(ch)
	wg.Wait()

	modelRows := readAllCSVRows(t, modelCSVPath)
	require.Len(t, modelRows, 5) // spacer + header + 3 model rows
	assert.Contains(t, modelRows[1], "registrant")
	assert.Contains(t, modelRows[1], "model")
	assert.Contains(t, modelRows[2], "kubernetes")
	assert.Contains(t, modelRows[3], "istio")
	assert.Contains(t, modelRows[4], "linkerd")

	compRows := readAllCSVRows(t, compCSVPath)
	require.Len(t, compRows, 6) // spacer + header + 4 component rows
	assert.Contains(t, compRows[1], "component")
	assert.Equal(t, "Pod", compRows[2][2])
	assert.Equal(t, "Service", compRows[3][2])
	assert.Equal(t, "VirtualService", compRows[4][2])
	assert.Equal(t, "ServiceProfile", compRows[5][2])

	gotModelPath, gotCompPath, _, err := GetCsv(dir)
	require.NoError(t, err)
	assert.Equal(t, modelCSVPath, gotModelPath)
	assert.Equal(t, compCSVPath, gotCompPath)

	assert.Equal(t, 2, modelBatchSize)
	assert.Equal(t, 1, compBatchSize)
}

func TestVerifyandUpdateSpreadsheetSheetsService(t *testing.T) {
	resetSpreadsheetGlobals(t, 2, 2)
	Log = nil

	type appendCall struct {
		path string
		rows int
	}
	var mu sync.Mutex
	var calls []appendCall
	var decodeErr error

	srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
		var body sheets.ValueRange
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			mu.Lock()
			if decodeErr == nil {
				decodeErr = err
			}
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		mu.Lock()
		calls = append(calls, appendCall{path: r.URL.Path, rows: len(body.Values)})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-123"}`))
	})

	ch := make(chan SpreadsheetData, 3)
	var wg sync.WaitGroup
	wg.Add(1)
	go VerifyandUpdateSpreadsheet("", &wg, srv, ch, "sheet-123", "", "")

	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "github", Model: "cert-manager", ModelDisplayName: "Cert Manager"},
		Components: []component.ComponentDefinition{makeComponentDef("Certificate")},
	}
	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "github", Model: "prometheus", ModelDisplayName: "Prometheus"},
		Components: []component.ComponentDefinition{makeComponentDef("Prometheus")},
	}
	ch <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "artifacthub", Model: "grafana", ModelDisplayName: "Grafana"},
		Components: []component.ComponentDefinition{makeComponentDef("Dashboard")},
	}
	close(ch)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	require.NoError(t, decodeErr)

	modelRows := 0
	compRows := 0
	modelBatches := 0
	compBatches := 0
	for _, call := range calls {
		switch {
		case strings.Contains(call.path, ModelsSheetAppendRange):
			modelBatches++
			modelRows += call.rows
		case strings.Contains(call.path, ComponentsSheetAppendRange):
			compBatches++
			compRows += call.rows
		}
	}

	assert.Equal(t, 3, modelRows)
	assert.Equal(t, 3, compRows)
	assert.Equal(t, 2, modelBatches)
	assert.Equal(t, 2, compBatches)
}

func TestVerifyandUpdateSpreadsheetRetainsFailedBatchesAndPropagatesErrors(t *testing.T) {
	t.Run("transient flush failure retains entries and commits on final retry", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		var attempts atomic.Int32
		var mu sync.Mutex
		var appendedModels []string

		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			var body sheets.ValueRange
			err := json.NewDecoder(r.Body).Decode(&body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) && attempts.Add(1) == 1 {
				http.Error(w, "temporary outage", http.StatusServiceUnavailable)
				return
			}
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				mu.Lock()
				for _, row := range body.Values {
					if len(row) > 2 {
						appendedModels = append(appendedModels, row[2].(string))
					}
				}
				mu.Unlock()
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		ch := make(chan SpreadsheetData, 2)
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"},
			Components: []component.ComponentDefinition{makeComponentDef("Pod")},
		}
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio"},
			Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
		}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		require.NoError(t, err)

		mu.Lock()
		assert.Equal(t, []string{"kubernetes", "istio"}, appendedModels)
		mu.Unlock()
		assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"])
		assert.True(t, RegistrantToModelsMap["meshery"]["istio"])
		assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["kubernetes"]["Pod"])
		assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["istio"]["VirtualService"])
	})

	t.Run("terminal failure keeps dedup state unpersisted so restored destination can retry", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		srvFail := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		})

		ch1 := make(chan SpreadsheetData, 1)
		ch1 <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "helm", ModelDisplayName: "Helm"},
			Components: []component.ComponentDefinition{makeComponentDef("Release")},
		}
		close(ch1)

		err := verifyAndUpdateSpreadsheet("", srvFail, ch1, "sheet-1", "", "")
		require.Error(t, err)
		assert.False(t, RegistrantToModelsMap["meshery"]["helm"])
		assert.False(t, RegistrantToModelsToComponentsMap["meshery"]["helm"]["Release"])

		var mu sync.Mutex
		var retriedModels []string
		srvRecover := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			var body sheets.ValueRange
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				mu.Lock()
				for _, row := range body.Values {
					if len(row) > 2 {
						retriedModels = append(retriedModels, row[2].(string))
					}
				}
				mu.Unlock()
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		ch2 := make(chan SpreadsheetData, 1)
		ch2 <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "helm", ModelDisplayName: "Helm"},
			Components: []component.ComponentDefinition{makeComponentDef("Release")},
		}
		close(ch2)

		err = verifyAndUpdateSpreadsheet("", srvRecover, ch2, "sheet-1", "", "")
		require.NoError(t, err)

		mu.Lock()
		assert.Equal(t, []string{"helm"}, retriedModels)
		mu.Unlock()
		assert.True(t, RegistrantToModelsMap["meshery"]["helm"])
		assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["helm"]["Release"])
	})

	t.Run("failed local CSV write rolls back partial write and keeps entries unpersisted", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		dir := t.TempDir()
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")

		origModelContent := ",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\nmeshery,Kubernetes,kubernetes,https://k8s.io,true\n"
		origCompContent := ",,,,\nregistrant,model,component,schema,capabilities\nmeshery,kubernetes,Pod,{},[]\n"
		require.NoError(t, os.WriteFile(modelCSVPath, []byte(origModelContent), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte(origCompContent), 0o600))

		injectedErr := errors.New("injected partial write error")
		var partialWritten atomic.Bool
		writeCSVFileFn = func(file *os.File, payload []byte) (int, error) {
			if file.Name() == modelCSVPath && len(payload) > 0 {
				half := len(payload) / 2
				if half == 0 {
					half = 1
				}
				n, err := file.Write(payload[:half])
				require.NoError(t, err)
				require.Greater(t, n, 0)
				partialWritten.Store(true)
				return n, injectedErr
			}
			return file.Write(payload)
		}

		ch := make(chan SpreadsheetData, 1)
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio"},
			Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
		}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath)
		require.Error(t, err)
		assert.ErrorIs(t, err, injectedErr)
		assert.False(t, isNonRetryableAppendError(err), "clean rollback must remain retryable")
		assert.True(t, partialWritten.Load(), "test must write partial bytes before failing")
		assert.False(t, RegistrantToModelsMap["meshery"]["istio"], "failed CSV write must not mark model persisted")

		gotModelBytes, readErr := os.ReadFile(modelCSVPath)
		require.NoError(t, readErr)
		assert.Equal(t, origModelContent, string(gotModelBytes), "confirmed rollback must restore original CSV content")
	})

	t.Run("incomplete rollback returns rollback error and stops automatic replay", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		appendRetryBackoff = 0
		Log = nil

		dir := t.TempDir()
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")

		origModelContent := ",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\n"
		origCompContent := ",,,,\nregistrant,model,component,schema,capabilities\n"
		require.NoError(t, os.WriteFile(modelCSVPath, []byte(origModelContent), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte(origCompContent), 0o600))

		writeErr := errors.New("write failed after partial bytes")
		rollbackErr := errors.New("truncate denied")
		var writeAttempts atomic.Int32
		writeCSVFileFn = func(file *os.File, payload []byte) (int, error) {
			if file.Name() == modelCSVPath {
				writeAttempts.Add(1)
				n, err := file.Write(payload[:1])
				require.NoError(t, err)
				return n, writeErr
			}
			return file.Write(payload)
		}
		truncateCSVFileFn = func(file *os.File, size int64) error {
			return rollbackErr
		}

		ch := make(chan SpreadsheetData, 2)
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "istio"}}
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "linkerd"}}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath)
		require.Error(t, err)
		assert.ErrorIs(t, err, writeErr)
		assert.ErrorIs(t, err, rollbackErr)
		assert.True(t, isNonRetryableAppendError(err), "incomplete rollback must stop automatic replay")
		assert.Equal(t, int32(1), writeAttempts.Load(), "incomplete rollback must not replay batch")
	})

	t.Run("non-NotExist stat error aborts before opening or removing existing CSV", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		csvPath := filepath.Join(t.TempDir(), "Models.csv")
		origContent := "registrant,model\nmeshery,kubernetes\n"
		require.NoError(t, os.WriteFile(csvPath, []byte(origContent), 0o600))

		statErr := errors.New("permission denied")
		var writeCalled atomic.Bool
		statCSVFileFn = func(name string) (os.FileInfo, error) {
			if name == csvPath {
				return nil, statErr
			}
			return os.Stat(name)
		}
		writeCSVFileFn = func(file *os.File, payload []byte) (int, error) {
			writeCalled.Store(true)
			return file.Write(payload)
		}

		err := appendSheet(nil, "", "", ModelsSheetAppendRange, [][]interface{}{{"meshery", "istio"}}, csvPath)
		require.Error(t, err)
		assert.ErrorIs(t, err, statErr)
		assert.False(t, writeCalled.Load())

		got, readErr := os.ReadFile(csvPath)
		require.NoError(t, readErr)
		assert.Equal(t, origContent, string(got))
	})

	t.Run("rollback truncates to seek end offset when file grows after pre-open stat", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		csvPath := filepath.Join(t.TempDir(), "Models.csv")
		initial := "registrant,model\nmeshery,kubernetes\n"
		grown := "meshery,cilium\n"
		require.NoError(t, os.WriteFile(csvPath, []byte(initial), 0o600))

		statCSVFileFn = func(name string) (os.FileInfo, error) {
			info, err := os.Stat(name)
			if name == csvPath && err == nil {
				f, openErr := os.OpenFile(csvPath, os.O_APPEND|os.O_WRONLY, 0o600)
				require.NoError(t, openErr)
				_, writeErr := f.WriteString(grown)
				require.NoError(t, writeErr)
				require.NoError(t, f.Close())
			}
			return info, err
		}

		injectedErr := errors.New("partial write after growth")
		writeCSVFileFn = func(file *os.File, payload []byte) (int, error) {
			n, err := file.Write(payload[:1])
			require.NoError(t, err)
			return n, injectedErr
		}

		err := appendSheet(nil, "", "", ModelsSheetAppendRange, [][]interface{}{{"meshery", "istio"}}, csvPath)
		require.Error(t, err)
		assert.ErrorIs(t, err, injectedErr)
		assert.False(t, isNonRetryableAppendError(err))

		got, readErr := os.ReadFile(csvPath)
		require.NoError(t, readErr)
		assert.Equal(t, initial+grown, string(got))
	})

	t.Run("replaced file between stat and open returns non-retryable error without writing", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		dir := t.TempDir()
		csvPath := filepath.Join(dir, "Models.csv")
		replacementPath := filepath.Join(dir, "Models.replacement.csv")
		initial := "registrant,model\nmeshery,kubernetes\n"
		replacement := "registrant,model\nmeshery,replaced-model\n"
		require.NoError(t, os.WriteFile(csvPath, []byte(initial), 0o600))
		require.NoError(t, os.WriteFile(replacementPath, []byte(replacement), 0o600))

		var writeCalled atomic.Bool
		statCSVFileFn = func(name string) (os.FileInfo, error) {
			info, err := os.Stat(name)
			if name == csvPath && err == nil {
				_ = os.SameFile(info, info)
				require.NoError(t, os.Rename(replacementPath, csvPath))
			}
			return info, err
		}
		writeCSVFileFn = func(file *os.File, payload []byte) (int, error) {
			writeCalled.Store(true)
			return file.Write(payload)
		}

		err := appendSheet(nil, "", "", ModelsSheetAppendRange, [][]interface{}{{"meshery", "istio"}}, csvPath)
		require.Error(t, err)
		assert.True(t, isNonRetryableAppendError(err))
		assert.False(t, writeCalled.Load())

		got, readErr := os.ReadFile(csvPath)
		require.NoError(t, readErr)
		assert.Equal(t, replacement, string(got))
	})

	t.Run("CSV path lock blocks append until the stable lock is released", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		csvPath := filepath.Join(t.TempDir(), "Models.csv")
		require.NoError(t, os.WriteFile(csvPath, []byte("registrant,model\nmeshery,kubernetes\n"), 0o600))

		lockPath, err := filepath.Abs(csvPath)
		require.NoError(t, err)
		lockFile, err := os.OpenFile(lockPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		require.NoError(t, err)
		require.NoError(t, lockCSVFileExclusive(lockFile))
		lockHeld := true
		t.Cleanup(func() {
			if lockHeld {
				_ = unlockCSVFile(lockFile)
				_ = lockFile.Close()
			}
		})

		done := make(chan error, 1)
		go func() {
			done <- appendSheet(nil, "", "", ModelsSheetAppendRange, [][]interface{}{{"meshery", "istio"}}, csvPath)
		}()

		select {
		case err := <-done:
			t.Fatalf("append completed while the stable path lock was held: %v", err)
		case <-time.After(100 * time.Millisecond):
		}

		require.NoError(t, unlockCSVFile(lockFile))
		require.NoError(t, lockFile.Close())
		lockHeld = false
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for append after releasing the stable path lock")
		}

		rows := readAllCSVRows(t, csvPath)
		require.Len(t, rows, 3)
		assert.Equal(t, []string{"meshery", "istio"}, rows[2])
	})

	t.Run("uncertain sheets append is not retried and identifies batch", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		appendRetryBackoff = 0
		Log = nil

		var attempts atomic.Int32
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				attempts.Add(1)
				// Send truncated JSON body so the client sees an unexpected EOF.
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"spreadsheetId":`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		ch := make(chan SpreadsheetData, 2)
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "kubernetes"}}
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "istio"}}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "uncertain append outcome")
		assert.Contains(t, err.Error(), ModelsSheetAppendRange)
		assert.Equal(t, int32(1), attempts.Load(), "uncertain INSERT_ROWS append must not be retried automatically")
	})

	t.Run("bounded batch size limits retries during write failure", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 2, 10)
		Log = nil
		fixedNow := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		nowFn = func() time.Time { return fixedNow }
		newRetryTimerFn = func(time.Duration) (<-chan time.Time, func()) {
			return nil, func() {}
		}

		var batchSizes []int
		var mu sync.Mutex
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			var body sheets.ValueRange
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				mu.Lock()
				batchSizes = append(batchSizes, len(body.Values))
				mu.Unlock()
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		})

		ch := make(chan SpreadsheetData, 5)
		for _, m := range []string{"m1", "m2", "m3", "m4", "m5"} {
			ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: m}}
		}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		require.Error(t, err)

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, 2, len(batchSizes), "must attempt once at threshold and once on close, not per message")
		for i, size := range batchSizes {
			assert.Equal(t, modelBatchSize, size, "attempt %d batch size must stay capped at modelBatchSize", i+1)
		}
	})

	t.Run("nonempty CSV missing required columns is rejected without appending", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		dir := t.TempDir()
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")
		origModel := "foo,bar\n1,2\n"
		origComp := "registrant,model\nmeshery,kubernetes\n"
		require.NoError(t, os.WriteFile(modelCSVPath, []byte(origModel), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte(origComp), 0o600))

		ch := make(chan SpreadsheetData, 1)
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "istio"},
			Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
		}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath)
		require.Error(t, err)

		gotModel, readErr := os.ReadFile(modelCSVPath)
		require.NoError(t, readErr)
		assert.Equal(t, origModel, string(gotModel))

		gotComp, readErr := os.ReadFile(compCSVPath)
		require.NoError(t, readErr)
		assert.Equal(t, origComp, string(gotComp))
	})

	t.Run("halted model destination stops admitting while components continue flushing", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		var modelAttempts, compAttempts atomic.Int32
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				modelAttempts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"spreadsheetId":`))
				return
			}
			compAttempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		ch := make(chan SpreadsheetData, 2)
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes"},
			Components: []component.ComponentDefinition{makeComponentDef("Pod")},
		}
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "istio"},
			Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
		}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		require.Error(t, err)
		assert.Equal(t, int32(1), modelAttempts.Load(), "halted model destination must not retry")
		assert.Equal(t, int32(2), compAttempts.Load(), "non-halted component destination must keep flushing")
		assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["istio"]["VirtualService"])
	})

	t.Run("retry timer fires on backoff expiration without new messages", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 10)
		appendRetryBackoff = 30 * time.Millisecond
		Log = nil

		var attempts atomic.Int32
		retried := make(chan struct{}, 1)
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				if attempts.Add(1) == 1 {
					http.Error(w, "temporary", http.StatusServiceUnavailable)
					return
				}
				select {
				case retried <- struct{}{}:
				default:
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		ch := make(chan SpreadsheetData)
		done := make(chan error, 1)
		var closeOnce sync.Once
		closeCh := func() {
			closeOnce.Do(func() { close(ch) })
		}
		var joined atomic.Bool
		t.Cleanup(func() {
			closeCh()
			if joined.Load() {
				return
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for updater goroutine cleanup")
			}
		})
		go func() {
			done <- verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		}()

		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "kubernetes"}}
		select {
		case <-retried:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for backoff retry timer to fire without new message")
		}
		closeCh()
		select {
		case err := <-done:
			joined.Store(true)
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for verifyAndUpdateSpreadsheet to return")
		}
		assert.Equal(t, int32(2), attempts.Load())
	})

	t.Run("permanent HTTP 400 rejection stops retrying immediately", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 10)
		Log = nil

		var attempts atomic.Int32
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				attempts.Add(1)
			}
			http.Error(w, "bad request", http.StatusBadRequest)
		})

		ch := make(chan SpreadsheetData, 2)
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "kubernetes"}}
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "istio"}}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		require.Error(t, err)
		assert.True(t, isNonRetryableAppendError(err))
		assert.Equal(t, int32(1), attempts.Load(), "permanent 400 rejection must not retry")
	})

	t.Run("duplicate identity columns are rejected during seeding and append", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		dir := t.TempDir()
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")
		origModel := "registrant,model,model\nmeshery,kubernetes,duplicate\n"
		origComp := "registrant,model,component\n"
		require.NoError(t, os.WriteFile(modelCSVPath, []byte(origModel), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte(origComp), 0o600))

		ch := make(chan SpreadsheetData, 1)
		ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: "istio"}}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate identity column")

		gotModel, readErr := os.ReadFile(modelCSVPath)
		require.NoError(t, readErr)
		assert.Equal(t, origModel, string(gotModel))
	})

	t.Run("locked identity recheck skips rows committed by another writer", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 10)
		Log = nil

		dir := t.TempDir()
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")
		require.NoError(t, os.WriteFile(modelCSVPath, []byte("registrant,model\nmeshery,kubernetes\n"), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte("registrant,model,component\n"), 0o600))

		// Simulate another writer committing istio after seeding before locked append runs.
		require.NoError(t, os.WriteFile(modelCSVPath, []byte("registrant,model\nmeshery,kubernetes\nmeshery,istio\n"), 0o600))

		sourceCols, rows, err := marshalStructToCSValuesWithHeader([]*ModelCSV{{Registrant: "meshery", Model: "istio"}})
		require.NoError(t, err)
		require.NoError(t, appendLocalCSVLocked(modelCSVPath, sourceCols, rows, modelRequiredCols, nil))

		gotRows := readAllCSVRows(t, modelCSVPath)
		require.Len(t, gotRows, 3, "already-committed row must not be appended twice")
	})

	t.Run("successful retry immediately flushes remaining full batches", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 2, 10)
		appendRetryBackoff = 25 * time.Millisecond
		Log = nil

		var attempts atomic.Int32
		flushedAll := make(chan struct{}, 1)
		srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
				n := attempts.Add(1)
				if n == 1 {
					http.Error(w, "temporary", http.StatusServiceUnavailable)
					return
				}
				if n == 3 {
					select {
					case flushedAll <- struct{}{}:
					default:
					}
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
		})

		ch := make(chan SpreadsheetData, 4)
		done := make(chan error, 1)
		var closeOnce sync.Once
		closeCh := func() { closeOnce.Do(func() { close(ch) }) }
		var joined atomic.Bool
		t.Cleanup(func() {
			closeCh()
			if joined.Load() {
				return
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for updater goroutine cleanup")
			}
		})
		go func() {
			done <- verifyAndUpdateSpreadsheet("", srv, ch, "sheet-1", "", "")
		}()

		for _, m := range []string{"m1", "m2", "m3", "m4"} {
			ch <- SpreadsheetData{Model: &ModelCSV{Registrant: "meshery", Model: m}}
		}
		select {
		case <-flushedAll:
		case <-time.After(2 * time.Second):
			t.Fatal("expected remaining full batch to flush immediately after retry succeeded")
		}
		closeCh()
		select {
		case err := <-done:
			joined.Store(true)
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for verifyAndUpdateSpreadsheet to return")
		}
		assert.Equal(t, int32(3), attempts.Load())
	})
}

func TestVerifyandUpdateSpreadsheetWithPreloadedStateSynchronizesGlobalDedup(t *testing.T) {
	resetSpreadsheetGlobals(t, 1, 1)
	Log = nil

	var modelRequests, compRequests atomic.Int32
	srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ModelsSheetAppendRange) {
			modelRequests.Add(1)
		} else if strings.Contains(r.URL.Path, ComponentsSheetAppendRange) {
			compRequests.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
	})

	preloaded := newPersistedIdentityState()
	first := make(chan SpreadsheetData, 1)
	first <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes"},
		Components: []component.ComponentDefinition{makeComponentDef("Pod")},
	}
	close(first)
	require.NoError(t, verifyAndUpdateSpreadsheetWithState("", srv, first, "sheet-1", "", "", preloaded))

	assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"])
	assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["kubernetes"]["Pod"])

	second := make(chan SpreadsheetData, 1)
	second <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes"},
		Components: []component.ComponentDefinition{makeComponentDef("Pod")},
	}
	close(second)
	require.NoError(t, verifyAndUpdateSpreadsheet("", srv, second, "sheet-1", "", ""))

	assert.Equal(t, int32(1), modelRequests.Load(), "a persisted model must append only once")
	assert.Equal(t, int32(1), compRequests.Load(), "a persisted component must append only once")
}

func TestVerifyandUpdateSpreadsheetWithLocalCSVSynchronizesGlobalDedup(t *testing.T) {
	resetSpreadsheetGlobals(t, 1, 1)
	Log = nil

	dir := t.TempDir()
	modelCSVPath := filepath.Join(dir, "Models.csv")
	compCSVPath := filepath.Join(dir, "Components.csv")
	require.NoError(t, os.WriteFile(modelCSVPath, []byte(",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\nmeshery,Kubernetes,kubernetes,,\n"), 0o600))
	require.NoError(t, os.WriteFile(compCSVPath, []byte(",,,,\nregistrant,model,component,schema,capabilities\nmeshery,kubernetes,Pod,{},[]\n"), 0o600))

	first := make(chan SpreadsheetData, 1)
	first <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "istio"},
		Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
	}
	close(first)
	require.NoError(t, verifyAndUpdateSpreadsheet("", nil, first, "", modelCSVPath, compCSVPath))

	assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"])
	assert.True(t, RegistrantToModelsMap["meshery"]["istio"])
	assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["kubernetes"]["Pod"])
	assert.True(t, RegistrantToModelsToComponentsMap["meshery"]["istio"]["VirtualService"])

	var requests atomic.Int32
	srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1"}`))
	})
	second := make(chan SpreadsheetData, 2)
	second <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes"},
		Components: []component.ComponentDefinition{makeComponentDef("Pod")},
	}
	second <- SpreadsheetData{
		Model:      &ModelCSV{Registrant: "meshery", Model: "istio"},
		Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
	}
	close(second)
	require.NoError(t, verifyAndUpdateSpreadsheet("", srv, second, "sheet-1", "", ""))
	assert.Zero(t, requests.Load(), "local CSV persistence must suppress a later duplicate remote append")
}

func TestInvokeGenerationFromSheetPropagatesSpreadsheetFailure(t *testing.T) {
	resetSpreadsheetGlobals(t, 1, 1)
	prevLog, prevLogErr, prevGen := Log, LogError, newGenerator
	Log = SetupLogger("sheet-err-test", false, io.Discard)
	LogError = Log
	t.Cleanup(func() {
		Log, LogError, newGenerator = prevLog, prevLogErr, prevGen
	})

	inputDir, err := os.MkdirTemp("", "sheet-err-input-*")
	require.NoError(t, err)
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(inputDir); rmErr != nil {
			t.Logf("cleanup failed for %s (unclosed csv.NewCSVParser handle until #1250 merges): %v", inputDir, rmErr)
		}
	})
	outputDir := t.TempDir()
	modelCSV := filepath.Join(inputDir, "Models.csv")
	compCSV := filepath.Join(inputDir, "Components.csv")
	require.NoError(t, os.WriteFile(modelCSV, []byte(",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\ngithub,Fake,fake,https://example.invalid/fake,true\n"), 0o600))
	require.NoError(t, os.WriteFile(compCSV, []byte(",,,,\nregistrant,model,component,schema,capabilities\ngithub,fake,Widget,{},[]\n"), 0o600))

	sentinelErr := errors.New("injected append boundary error")
	var reachedAppend atomic.Bool
	appendSheetFn = func(srv *sheets.Service, cred, sheetId, appendRange string, values [][]interface{}, csvPaths ...string) error {
		reachedAppend.Store(true)
		return sentinelErr
	}

	newGenerator = func(string, string, string) (models.PackageManager, error) {
		return fakePackageManager{pkg: fakePackage{kinds: []string{"Widget", "Gadget"}}}, nil
	}

	var wg sync.WaitGroup
	err = InvokeGenerationFromSheetWithOptions(
		&wg, outputDir, 0, 0, "", "fake", modelCSV, compCSV, "", "", 0, nil, DefaultGenerationOptions(),
	)
	require.Error(t, err)
	assert.True(t, reachedAppend.Load(), "generation test must reach append boundary after seeding succeeds")
	assert.ErrorIs(t, err, sentinelErr)
}

func TestVerifyandUpdateSpreadsheetDrainsChannelOnSeedError(t *testing.T) {
	cases := []struct {
		name         string
		modelContent string
		compContent  string
		checkComp    bool
	}{
		{
			name:         "models CSV seed error",
			modelContent: ",,,,\n\"unclosed",
			compContent:  ",,,,\nregistrant,model,component,schema,capabilities\n",
			checkComp:    true,
		},
		{
			name:         "components CSV seed error",
			modelContent: ",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\n",
			compContent:  ",,,,\n\"unclosed",
			checkComp:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetSpreadsheetGlobals(t, 10, 10)
			Log = nil

			dir := t.TempDir()
			modelCSVPath := filepath.Join(dir, "Models.csv")
			compCSVPath := filepath.Join(dir, "Components.csv")
			require.NoError(t, os.WriteFile(modelCSVPath, []byte(tc.modelContent), 0o600))
			require.NoError(t, os.WriteFile(compCSVPath, []byte(tc.compContent), 0o600))

			ch := make(chan SpreadsheetData)
			errCh := make(chan error, 1)
			var closeOnce sync.Once
			closeCh := func() { closeOnce.Do(func() { close(ch) }) }
			var joined atomic.Bool
			t.Cleanup(func() {
				closeCh()
				if joined.Load() {
					return
				}
				select {
				case <-errCh:
				case <-time.After(2 * time.Second):
					t.Errorf("timed out waiting for updater goroutine cleanup")
				}
			})
			go func() {
				errCh <- verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath)
			}()

			select {
			case ch <- SpreadsheetData{
				Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes"},
				Components: []component.ComponentDefinition{makeComponentDef("Pod")},
			}:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out sending to unbuffered spreadsheetUpdateChan on seed error")
			}
			closeCh()

			select {
			case err := <-errCh:
				joined.Store(true)
				require.Error(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for verifyAndUpdateSpreadsheet to return")
			}

			if tc.checkComp {
				got, readErr := os.ReadFile(compCSVPath)
				require.NoError(t, readErr)
				assert.Equal(t, tc.compContent, string(got), "seed error in Models.csv must prevent writes to Components.csv")
			} else {
				got, readErr := os.ReadFile(modelCSVPath)
				require.NoError(t, readErr)
				assert.Equal(t, tc.modelContent, string(got), "seed error in Components.csv must prevent writes to Models.csv")
			}
		})
	}
}

func TestVerifyandUpdateSpreadsheetHeaderNewlineAndIsolation(t *testing.T) {
	t.Run("bare CR at EOF prepends LF before append", func(t *testing.T) {
		dir := t.TempDir()
		csvPath := filepath.Join(dir, "Models.csv")
		require.NoError(t, os.WriteFile(csvPath, []byte("a,b\nc,d\r"), 0o600))

		require.NoError(t, appendSheet(nil, "", "", ModelsSheetAppendRange, [][]interface{}{{"e", "f"}}, csvPath))

		rows := readAllCSVRows(t, csvPath)
		require.Len(t, rows, 3)
		assert.Equal(t, []string{"a", "b"}, rows[0])
		assert.Equal(t, []string{"c", "d"}, rows[1])
		assert.Equal(t, []string{"e", "f"}, rows[2])
	})

	t.Run("findCSVHeaderRow prefers valid first row and requires identity columns", func(t *testing.T) {
		records := [][]string{
			{"registrant", "model", "modelDisplayName", "custom1", "custom2"},
			{"github", "shape", "docs", "website", "category"},
		}
		idx, header := findCSVHeaderRow(records, []string{"registrant", "model", "shape", "docs", "website", "category"})
		assert.Equal(t, 0, idx)
		assert.Equal(t, records[0], header)

		withSpacer := [][]string{
			{"", "", ""},
			{"registrant", "model", "component"},
		}
		idx, header = findCSVHeaderRow(withSpacer, []string{"registrant", "model", "component"})
		assert.Equal(t, 1, idx)
		assert.Equal(t, withSpacer[1], header)
	})

	t.Run("seeding CSV A does not suppress rows in CSV B", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 10, 10)
		Log = nil

		dirA := t.TempDir()
		modelA := filepath.Join(dirA, "Models.csv")
		compA := filepath.Join(dirA, "Components.csv")
		require.NoError(t, os.WriteFile(modelA, []byte(",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\nmeshery,Kubernetes,kubernetes,https://k8s.io,true\n"), 0o600))
		require.NoError(t, os.WriteFile(compA, []byte(",,,,\nregistrant,model,component,schema,capabilities\nmeshery,kubernetes,Pod,{},[]\n"), 0o600))

		chA := make(chan SpreadsheetData, 1)
		chA <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"},
			Components: []component.ComponentDefinition{makeComponentDef("Pod")},
		}
		close(chA)
		require.NoError(t, verifyAndUpdateSpreadsheet("", nil, chA, "", modelA, compA))

		dirB := t.TempDir()
		modelB := filepath.Join(dirB, "Models.csv")
		compB := filepath.Join(dirB, "Components.csv")
		chB := make(chan SpreadsheetData, 1)
		chB <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes"},
			Components: []component.ComponentDefinition{makeComponentDef("Pod")},
		}
		close(chB)
		require.NoError(t, verifyAndUpdateSpreadsheet("", nil, chB, "", modelB, compB))

		modelRowsB := readAllCSVRows(t, modelB)
		require.Len(t, modelRowsB, 3) // spacer + header + kubernetes
		assert.Contains(t, modelRowsB[2], "kubernetes")

		compRowsB := readAllCSVRows(t, compB)
		require.Len(t, compRowsB, 3) // spacer + header + Pod
		assert.Equal(t, "Pod", compRowsB[2][2])
	})
}

func TestVerifyandUpdateSpreadsheetAlignsAndDeduplicatesExistingCSVs(t *testing.T) {
	t.Run("abbreviated 5-column CSV deduplicates existing model and preserves column width", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 10, 10)
		Log = nil

		dir, err := os.MkdirTemp("", "sheet-align-5col-*")
		require.NoError(t, err)
		t.Cleanup(func() {
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				t.Logf("cleanup failed for %s (unclosed csv.NewCSVParser handle until #1250 merges): %v", dir, rmErr)
			}
		})
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")

		// Intentionally omit trailing newline to verify clean newline handling before append.
		require.NoError(t, os.WriteFile(modelCSVPath, []byte(",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\nmeshery,Kubernetes,kubernetes,https://k8s.io,true"), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte(",,,,\nregistrant,model,component,schema,capabilities\nmeshery,kubernetes,Pod,{},[]\n"), 0o600))

		ch := make(chan SpreadsheetData, 2)
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "kubernetes", ModelDisplayName: "Kubernetes", SourceURL: "https://k8s.io", PublishToRegistry: "true"},
			Components: []component.ComponentDefinition{makeComponentDef("Pod")},
		}
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio", SourceURL: "https://istio.io", PublishToRegistry: "true", Category: category.CategoryDefinitionName("Cloud Native Network")},
			Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
		}
		close(ch)

		require.NoError(t, verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath))

		modelRows := readAllCSVRows(t, modelCSVPath)
		require.Len(t, modelRows, 4) // spacer + header + 2 models (kubernetes not duplicated)
		assert.Len(t, modelRows[3], 5)
		assert.Equal(t, []string{"meshery", "Istio", "istio", "https://istio.io", "true"}, modelRows[3])

		compRows := readAllCSVRows(t, compCSVPath)
		require.Len(t, compRows, 4) // spacer + header + 2 components (Pod not duplicated)
		assert.Len(t, compRows[3], 5)
		assert.Equal(t, "VirtualService", compRows[3][2])

		// Re-parse using utils/csv.NewCSVParser to verify field count and mapping stay valid.
		parser, err := csvUtils.NewCSVParser[ModelCSV](modelCSVPath, 1, nil, func(_ []string, _ []string) bool { return true })
		require.NoError(t, err)
		parsedCh := make(chan ModelCSV, 4)
		errCh := make(chan error, 4)
		require.NoError(t, parser.Parse(parsedCh, errCh))
		close(parsedCh)
		close(errCh)
		for parseErr := range errCh {
			require.NoError(t, parseErr)
		}

		var parsed []ModelCSV
		for m := range parsedCh {
			parsed = append(parsed, m)
		}
		require.Len(t, parsed, 2)
		assert.Equal(t, "kubernetes", parsed[0].Model)
		assert.Equal(t, "istio", parsed[1].Model)
		assert.Equal(t, "https://istio.io", parsed[1].SourceURL)
		assert.Equal(t, "true", parsed[1].PublishToRegistry)
	})

	t.Run("reordered columns CSV writes fields under matching headers", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 10, 10)
		Log = nil

		dir, err := os.MkdirTemp("", "sheet-align-reorder-*")
		require.NoError(t, err)
		t.Cleanup(func() {
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				t.Logf("cleanup failed for %s (unclosed csv.NewCSVParser handle until #1250 merges): %v", dir, rmErr)
			}
		})
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")

		require.NoError(t, os.WriteFile(modelCSVPath, []byte("publishToRegistry,model,category,registrant,modelDisplayName\ntrue,kubernetes,Orchestration,meshery,Kubernetes\n"), 0o600))

		ch := make(chan SpreadsheetData, 1)
		ch <- SpreadsheetData{
			Model: &ModelCSV{
				Registrant:        "github",
				ModelDisplayName:  "Cert Manager",
				Model:             "cert-manager",
				Category:          category.CategoryDefinitionName("Security & Compliance"),
				PublishToRegistry: "false",
			},
		}
		close(ch)

		require.NoError(t, verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath))

		rows := readAllCSVRows(t, modelCSVPath)
		require.Len(t, rows, 3)
		assert.Equal(t, []string{"false", "cert-manager", "Security & Compliance", "github", "Cert Manager"}, rows[2])

		parser, err := csvUtils.NewCSVParser[ModelCSV](modelCSVPath, 0, nil, func(_ []string, _ []string) bool { return true })
		require.NoError(t, err)
		parsedCh := make(chan ModelCSV, 4)
		errCh := make(chan error, 4)
		require.NoError(t, parser.Parse(parsedCh, errCh))
		close(parsedCh)
		close(errCh)
		for parseErr := range errCh {
			require.NoError(t, parseErr)
		}

		var parsed []ModelCSV
		for m := range parsedCh {
			parsed = append(parsed, m)
		}
		require.Len(t, parsed, 2)
		assert.Equal(t, "cert-manager", parsed[1].Model)
		assert.Equal(t, "github", parsed[1].Registrant)
		assert.Equal(t, "Cert Manager", parsed[1].ModelDisplayName)
		assert.Equal(t, category.CategoryDefinitionName("Security & Compliance"), parsed[1].Category)
		assert.Equal(t, "false", parsed[1].PublishToRegistry)
	})
}
