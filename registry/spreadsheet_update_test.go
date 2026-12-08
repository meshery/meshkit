package registry

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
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
	assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"])
	assert.True(t, RegistrantToModelsMap["meshery"]["istio"])
	assert.Equal(t, 100, modelBatchSize)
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
	assert.True(t, RegistrantToModelsToComponentsMap["artifacthub"]["argo-cd"]["Application"])
	assert.True(t, RegistrantToModelsToComponentsMap["artifacthub"]["argo-cd"]["AppProject"])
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
	require.Len(t, modelRows, 3)
	assert.Contains(t, modelRows[0], "kubernetes")
	assert.Contains(t, modelRows[1], "istio")
	assert.Contains(t, modelRows[2], "linkerd")

	compRows := readAllCSVRows(t, compCSVPath)
	require.Len(t, compRows, 4)
	assert.Equal(t, "Pod", compRows[0][2])
	assert.Equal(t, "Service", compRows[1][2])
	assert.Equal(t, "VirtualService", compRows[2][2])
	assert.Equal(t, "ServiceProfile", compRows[3][2])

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

	srv := newTestSheetsService(t, func(w http.ResponseWriter, r *http.Request) {
		var body sheets.ValueRange
		err := json.NewDecoder(r.Body).Decode(&body)
		require.NoError(t, err)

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
