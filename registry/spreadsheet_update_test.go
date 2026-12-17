package registry

import (
	"context"
	"encoding/csv"
	"encoding/json"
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
				http.Error(w, "temporary outage", http.StatusInternalServerError)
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

	t.Run("failed local CSV write preserves existing content and keeps entries unpersisted", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 1, 1)
		Log = nil

		dir := t.TempDir()
		modelCSVPath := filepath.Join(dir, "Models.csv")
		compCSVPath := filepath.Join(dir, "Components.csv")

		origModelContent := ",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\nmeshery,Kubernetes,kubernetes,https://k8s.io,true\n"
		origCompContent := ",,,,\nregistrant,model,component,schema,capabilities\nmeshery,kubernetes,Pod,{},[]\n"
		require.NoError(t, os.WriteFile(modelCSVPath, []byte(origModelContent), 0o600))
		require.NoError(t, os.WriteFile(compCSVPath, []byte(origCompContent), 0o600))

		require.NoError(t, os.Chmod(modelCSVPath, 0o444))
		t.Cleanup(func() { _ = os.Chmod(modelCSVPath, 0o600) })

		ch := make(chan SpreadsheetData, 1)
		ch <- SpreadsheetData{
			Model:      &ModelCSV{Registrant: "meshery", Model: "istio", ModelDisplayName: "Istio"},
			Components: []component.ComponentDefinition{makeComponentDef("VirtualService")},
		}
		close(ch)

		err := verifyAndUpdateSpreadsheet("", nil, ch, "", modelCSVPath, compCSVPath)
		require.Error(t, err)
		assert.False(t, RegistrantToModelsMap["meshery"]["istio"], "failed CSV write must not mark model persisted")
		assert.True(t, RegistrantToModelsMap["meshery"]["kubernetes"], "existing seeded model must remain marked persisted")

		gotModelBytes, readErr := os.ReadFile(modelCSVPath)
		require.NoError(t, readErr)
		assert.Equal(t, origModelContent, string(gotModelBytes), "failed write must leave existing CSV content intact")
	})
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
	t.Cleanup(func() { _ = os.RemoveAll(inputDir) })
	outputDir := t.TempDir()
	modelCSV := filepath.Join(inputDir, "Models.csv")
	compCSV := filepath.Join(inputDir, "Components.csv")
	require.NoError(t, os.WriteFile(modelCSV, []byte(",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\ngithub,Fake,fake,https://example.invalid/fake,true\n"), 0o600))
	require.NoError(t, os.WriteFile(compCSV, []byte(",,,,\nregistrant,model,component,schema,capabilities\ngithub,fake,Widget,{},[]\n"), 0o600))

	// Corrupt Components.csv after parsing so verifyAndUpdateSpreadsheet fails
	// deterministically across platforms when appending the newly generated component.
	newGenerator = func(string, string, string) (models.PackageManager, error) {
		require.NoError(t, os.WriteFile(compCSV, []byte(",,,,\n\"unclosed"), 0o600))
		return fakePackageManager{pkg: fakePackage{kinds: []string{"Widget", "Gadget"}}}, nil
	}

	var wg sync.WaitGroup
	err = InvokeGenerationFromSheetWithOptions(
		&wg, outputDir, 0, 0, "", "fake", modelCSV, compCSV, "", "", 0, nil, DefaultGenerationOptions(),
	)
	require.Error(t, err)
}

func TestVerifyandUpdateSpreadsheetDrainsChannelOnSeedError(t *testing.T) {
	cases := []struct {
		name         string
		modelContent string
		compContent  string
	}{
		{
			name:         "models CSV seed error",
			modelContent: ",,,,\n\"unclosed",
			compContent:  ",,,,\nregistrant,model,component,schema,capabilities\n",
		},
		{
			name:         "components CSV seed error",
			modelContent: ",,,,\nregistrant,modelDisplayName,model,sourceURL,publishToRegistry\n",
			compContent:  ",,,,\n\"unclosed",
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
			close(ch)

			select {
			case err := <-errCh:
				require.Error(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for verifyAndUpdateSpreadsheet to return")
			}
		})
	}
}

func TestVerifyandUpdateSpreadsheetAlignsAndDeduplicatesExistingCSVs(t *testing.T) {
	t.Run("abbreviated 5-column CSV deduplicates existing model and preserves column width", func(t *testing.T) {
		resetSpreadsheetGlobals(t, 10, 10)
		Log = nil

		dir, err := os.MkdirTemp("", "sheet-align-5col-*")
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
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
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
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
