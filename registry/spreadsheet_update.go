package registry

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	cuecsv "cuelang.org/go/pkg/encoding/csv"
	"github.com/gocarina/gocsv"
	"github.com/meshery/meshkit/utils"
	csvUtils "github.com/meshery/meshkit/utils/csv"
	"github.com/meshery/schemas/models/v1beta3/component"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/sheets/v4"
)

type SpreadsheetData struct {
	Model      *ModelCSV
	Components []component.ComponentDefinition
}

var (
	compBatchSize  = 100
	modelBatchSize = 100

	// refers to all cells in the fourth row (explain how is table clulte in ghsset and henc this rang is valid and will not reuire udpate or when it hould require update)
	ComponentsSheetAppendRange = "Components!A4"
	ModelsSheetAppendRange     = "Models!A4"

	appendRetryBackoff = 5 * time.Second
	nowFn              = time.Now
	newRetryTimerFn    = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTimer(d)
		stop := func() {
			stopTimer(t)
		}
		return t.C, stop
	}
	statCSVFileFn  = os.Stat
	writeCSVFileFn = func(file *os.File, payload []byte) (int, error) {
		return file.Write(payload)
	}
	truncateCSVFileFn = func(file *os.File, size int64) error {
		return file.Truncate(size)
	}
	appendSheetFn = appendSheet

	csvPathLocks      sync.Map
	modelRequiredCols = []string{"registrant", "model"}
	compRequiredCols  = []string{"registrant", "model", "component"}
)

func getCSVPathMutex(csvPath string) *sync.Mutex {
	absPath, err := filepath.Abs(csvPath)
	if err != nil {
		absPath = filepath.Clean(csvPath)
	}
	mu, _ := csvPathLocks.LoadOrStore(absPath, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

func getCSVPathLockPath(csvPath string) string {
	absPath, err := filepath.Abs(csvPath)
	if err != nil {
		absPath = filepath.Clean(csvPath)
	}
	return absPath + ".lock"
}

func openCSVPathLock(csvPath string) (*os.File, error) {
	lockFile, err := os.OpenFile(getCSVPathLockPath(csvPath), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, err
	}
	if err := lockCSVFileExclusive(lockFile); err != nil {
		closeErr := lockFile.Close()
		return nil, errors.Join(err, closeErr)
	}
	return lockFile, nil
}

func releaseCSVPathLock(lockFile *os.File) error {
	unlockErr := unlockCSVFile(lockFile)
	closeErr := lockFile.Close()
	return errors.Join(unlockErr, closeErr)
}

type modelIdentityKey struct {
	registrant string
	model      string
}

type compIdentityKey struct {
	registrant string
	model      string
	kind       string
}

// nonRetryableAppendError signals that an append failure either left the destination
// in an uncertain state or failed to roll back, so automatic replay must stop.
type nonRetryableAppendError struct {
	err error
}

func (e *nonRetryableAppendError) Error() string { return e.err.Error() }
func (e *nonRetryableAppendError) Unwrap() error { return e.err }

func isNonRetryableAppendError(err error) bool {
	var target *nonRetryableAppendError
	return errors.As(err, &target)
}

func classifySheetsError(err error, sheetId, appendRange string, rowCount int) error {
	appendErr := ErrAppendToSheet(err, sheetId)
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return appendErr
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusRequestEntityTooLarge:
			return &nonRetryableAppendError{
				err: fmt.Errorf("permanent append rejection for range %s (%d rows): %w", appendRange, rowCount, appendErr),
			}
		}
	}
	return &nonRetryableAppendError{
		err: fmt.Errorf("uncertain append outcome for range %s (%d rows): %w", appendRange, rowCount, appendErr),
	}
}

type persistedIdentityState struct {
	models map[string]map[string]bool
	comps  map[string]map[string]map[string]bool
}

func newPersistedIdentityState() *persistedIdentityState {
	return &persistedIdentityState{
		models: make(map[string]map[string]bool),
		comps:  make(map[string]map[string]map[string]bool),
	}
}

func cloneModelsMap(src map[string]map[string]bool) map[string]map[string]bool {
	dst := make(map[string]map[string]bool, len(src))
	for reg, models := range src {
		dst[reg] = make(map[string]bool, len(models))
		for m, v := range models {
			dst[reg][m] = v
		}
	}
	return dst
}

func cloneCompsMap(src map[string]map[string]map[string]bool) map[string]map[string]map[string]bool {
	dst := make(map[string]map[string]map[string]bool, len(src))
	for reg, models := range src {
		dst[reg] = make(map[string]map[string]bool, len(models))
		for m, comps := range models {
			dst[reg][m] = make(map[string]bool, len(comps))
			for c, v := range comps {
				dst[reg][m][c] = v
			}
		}
	}
	return dst
}

func markModelInMap(target map[string]map[string]bool, registrant, model string) {
	if registrant == "" && model == "" {
		return
	}
	if target[registrant] == nil {
		target[registrant] = make(map[string]bool)
	}
	target[registrant][model] = true
}

func markCompInMap(target map[string]map[string]map[string]bool, registrant, model, compKind string) {
	if target[registrant] == nil {
		target[registrant] = make(map[string]map[string]bool)
	}
	if target[registrant][model] == nil {
		target[registrant][model] = make(map[string]bool)
	}
	target[registrant][model][compKind] = true
}

// registrant:model:component:[true/false]
// Tracks component identities already persisted in the component sheet.
var RegistrantToModelsToComponentsMap = make(map[string]map[string]map[string]bool)

// registrant:model:[true/false]
// Tracks models already present in the models sheet.
var RegistrantToModelsMap = make(map[string]map[string]bool)

func ProcessModelToComponentsMap(existingComponents map[string]map[string][]ComponentCSV) {
	if RegistrantToModelsToComponentsMap == nil {
		RegistrantToModelsToComponentsMap = make(map[string]map[string]map[string]bool)
	}
	for registrant, models := range existingComponents {
		for model, comps := range models {
			for _, comp := range comps {
				markComponentPersisted(registrant, model, comp.Component)
			}
		}
	}
}

// ProcessModelToModelsMap adds existing model sheet entries to RegistrantToModelsMap.
func ProcessModelToModelsMap(existingModels []ModelCSV) {
	if RegistrantToModelsMap == nil {
		RegistrantToModelsMap = make(map[string]map[string]bool)
	}
	for _, m := range existingModels {
		markModelPersisted(m.Registrant, m.Model)
	}
}

func markModelPersisted(registrant, model string) {
	markModelInMap(RegistrantToModelsMap, registrant, model)
}

func markComponentPersisted(registrant, model, compKind string) {
	markCompInMap(RegistrantToModelsToComponentsMap, registrant, model, compKind)
}

func syncPersistedIdentityState(state *persistedIdentityState) {
	if RegistrantToModelsMap == nil {
		RegistrantToModelsMap = make(map[string]map[string]bool)
	}
	if RegistrantToModelsToComponentsMap == nil {
		RegistrantToModelsToComponentsMap = make(map[string]map[string]map[string]bool)
	}
	for registrant, models := range state.models {
		for model, persisted := range models {
			if persisted {
				markModelPersisted(registrant, model)
			}
		}
	}
	for registrant, models := range state.comps {
		for model, comps := range models {
			for comp, persisted := range comps {
				if persisted {
					markComponentPersisted(registrant, model, comp)
				}
			}
		}
	}
}

func addEntriesInCompUpdateList(modelEntry *ModelCSV, compEntries []component.ComponentDefinition, compList []*ComponentCSV) []*ComponentCSV {
	if modelEntry == nil {
		return compList
	}
	pending := make(map[compIdentityKey]bool, len(compList))
	for _, existing := range compList {
		if existing != nil {
			pending[compIdentityKey{existing.Registrant, existing.Model, existing.Component}] = true
		}
	}
	return addEntriesInCompUpdateListWithState(modelEntry, compEntries, compList, RegistrantToModelsToComponentsMap, pending)
}

func addEntriesInCompUpdateListWithState(
	modelEntry *ModelCSV,
	compEntries []component.ComponentDefinition,
	compList []*ComponentCSV,
	persistedComps map[string]map[string]map[string]bool,
	pending map[compIdentityKey]bool,
) []*ComponentCSV {
	if modelEntry == nil {
		return compList
	}
	registrant := modelEntry.Registrant
	model := modelEntry.Model
	persisted := persistedComps[registrant][model]
	for _, comp := range compEntries {
		kind := comp.Component.Kind
		key := compIdentityKey{registrant, model, kind}
		if persisted[kind] || pending[key] {
			continue
		}
		pending[key] = true
		compList = append(compList, ConvertCompDefToCompCSV(modelEntry, comp))
	}
	return compList
}

func addEntriesInModelUpdateList(modelEntry *ModelCSV, modelList []*ModelCSV) []*ModelCSV {
	if modelEntry == nil {
		return modelList
	}
	pending := make(map[modelIdentityKey]bool, len(modelList))
	for _, existing := range modelList {
		if existing != nil {
			pending[modelIdentityKey{existing.Registrant, existing.Model}] = true
		}
	}
	return addEntriesInModelUpdateListWithState(modelEntry, modelList, RegistrantToModelsMap, pending)
}

func addEntriesInModelUpdateListWithState(
	modelEntry *ModelCSV,
	modelList []*ModelCSV,
	persistedModels map[string]map[string]bool,
	pending map[modelIdentityKey]bool,
) []*ModelCSV {
	if modelEntry == nil {
		return modelList
	}
	key := modelIdentityKey{modelEntry.Registrant, modelEntry.Model}
	if persistedModels[key.registrant][key.model] || pending[key] {
		return modelList
	}
	pending[key] = true
	return append(modelList, modelEntry)
}

func flushSheetBatch[K any](entries []*K, minBatch, maxBatch int, updateFn func([]*K) error, onSuccess func([]*K)) ([]*K, error) {
	if len(entries) == 0 || len(entries) < minBatch {
		return entries, nil
	}
	batchLen := len(entries)
	if maxBatch > 0 && batchLen > maxBatch {
		batchLen = maxBatch
	}
	batch := entries[:batchLen]
	if err := updateFn(batch); err != nil {
		if Log != nil {
			Log.Error(err)
		}
		return entries, err
	}
	if onSuccess != nil {
		onSuccess(batch)
	}
	return entries[batchLen:], nil
}

// VerifyandUpdateSpreadsheet deduplicates model and component entries from spreadsheetUpdateChan
// and appends new rows in batches to the target Google Sheet or local CSV files.
func VerifyandUpdateSpreadsheet(cred string, wg *sync.WaitGroup, srv *sheets.Service, spreadsheetUpdateChan chan SpreadsheetData, sheetId, modelCSVFilePath, componentCSVFilePath string) {
	defer wg.Done()
	_ = verifyAndUpdateSpreadsheet(cred, srv, spreadsheetUpdateChan, sheetId, modelCSVFilePath, componentCSVFilePath)
}

func verifyAndUpdateSpreadsheet(cred string, srv *sheets.Service, spreadsheetUpdateChan chan SpreadsheetData, sheetId, modelCSVFilePath, componentCSVFilePath string) error {
	return verifyAndUpdateSpreadsheetWithState(cred, srv, spreadsheetUpdateChan, sheetId, modelCSVFilePath, componentCSVFilePath, nil)
}

func stopTimer(t *time.Timer) {
	if t == nil {
		return
	}
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

func verifyAndUpdateSpreadsheetWithState(
	cred string,
	srv *sheets.Service,
	spreadsheetUpdateChan chan SpreadsheetData,
	sheetId, modelCSVFilePath, componentCSVFilePath string,
	preloaded *persistedIdentityState,
) error {
	defer func() {
		if spreadsheetUpdateChan != nil {
			for range spreadsheetUpdateChan {
			}
		}
	}()

	state := newPersistedIdentityState()

	var modelSeedInfo, compSeedInfo os.FileInfo

	if modelCSVFilePath != "" {
		info, err := seedModelsFromCSV(modelCSVFilePath, state.models)
		if err != nil {
			if Log != nil {
				Log.Error(err)
			}
			return err
		}
		modelSeedInfo = info
	} else if preloaded != nil {
		state.models = cloneModelsMap(preloaded.models)
	} else {
		state.models = cloneModelsMap(RegistrantToModelsMap)
	}

	if componentCSVFilePath != "" {
		info, err := seedComponentsFromCSV(componentCSVFilePath, state.comps)
		if err != nil {
			if Log != nil {
				Log.Error(err)
			}
			return err
		}
		compSeedInfo = info
	} else if preloaded != nil {
		state.comps = cloneCompsMap(preloaded.comps)
	} else {
		state.comps = cloneCompsMap(RegistrantToModelsToComponentsMap)
	}
	syncPersistedIdentityState(state)

	entriesToBeAddedInCompSheet := []*ComponentCSV{}
	entriesToBeAddedInModelSheet := []*ModelCSV{}
	pendingModels := make(map[modelIdentityKey]bool)
	pendingComps := make(map[compIdentityKey]bool)

	var modelFlushErr, compFlushErr error
	var modelHalted, compHalted bool
	var modelNextRetry, compNextRetry time.Time
	var modelTimerC, compTimerC <-chan time.Time
	var stopModelTimer, stopCompTimer func()
	clearModelTimer := func() {
		if stopModelTimer != nil {
			stopModelTimer()
			stopModelTimer = nil
		}
		modelTimerC = nil
	}
	clearCompTimer := func() {
		if stopCompTimer != nil {
			stopCompTimer()
			stopCompTimer = nil
		}
		compTimerC = nil
	}
	defer func() {
		clearModelTimer()
		clearCompTimer()
	}()

	flushModels := func(minBatch int, force bool) bool {
		if modelHalted || len(entriesToBeAddedInModelSheet) == 0 || len(entriesToBeAddedInModelSheet) < minBatch {
			return false
		}
		if !force && !modelNextRetry.IsZero() && nowFn().Before(modelNextRetry) {
			return false
		}
		var err error
		entriesToBeAddedInModelSheet, err = flushSheetBatch(
			entriesToBeAddedInModelSheet,
			minBatch,
			modelBatchSize,
			func(batch []*ModelCSV) error {
				return updateModelsSheetWithInfo(srv, cred, sheetId, batch, modelCSVFilePath, &modelSeedInfo)
			},
			func(flushed []*ModelCSV) {
				for _, entry := range flushed {
					if entry != nil {
						delete(pendingModels, modelIdentityKey{entry.Registrant, entry.Model})
						markModelInMap(state.models, entry.Registrant, entry.Model)
						markModelPersisted(entry.Registrant, entry.Model)
					}
				}
			},
		)
		modelFlushErr = err
		if err != nil {
			if isNonRetryableAppendError(err) {
				modelHalted = true
				modelNextRetry = time.Time{}
				clearModelTimer()
			} else {
				modelNextRetry = nowFn().Add(appendRetryBackoff)
				if appendRetryBackoff > 0 {
					clearModelTimer()
					modelTimerC, stopModelTimer = newRetryTimerFn(appendRetryBackoff)
				}
			}
			return false
		}
		modelNextRetry = time.Time{}
		clearModelTimer()
		return true
	}

	flushComps := func(minBatch int, force bool) bool {
		if compHalted || len(entriesToBeAddedInCompSheet) == 0 || len(entriesToBeAddedInCompSheet) < minBatch {
			return false
		}
		if !force && !compNextRetry.IsZero() && nowFn().Before(compNextRetry) {
			return false
		}
		var err error
		entriesToBeAddedInCompSheet, err = flushSheetBatch(
			entriesToBeAddedInCompSheet,
			minBatch,
			compBatchSize,
			func(batch []*ComponentCSV) error {
				return updateComponentsSheetWithInfo(srv, cred, sheetId, batch, componentCSVFilePath, &compSeedInfo)
			},
			func(flushed []*ComponentCSV) {
				for _, entry := range flushed {
					if entry != nil {
						delete(pendingComps, compIdentityKey{entry.Registrant, entry.Model, entry.Component})
						markCompInMap(state.comps, entry.Registrant, entry.Model, entry.Component)
						markComponentPersisted(entry.Registrant, entry.Model, entry.Component)
					}
				}
			},
		)
		compFlushErr = err
		if err != nil {
			if isNonRetryableAppendError(err) {
				compHalted = true
				compNextRetry = time.Time{}
				clearCompTimer()
			} else {
				compNextRetry = nowFn().Add(appendRetryBackoff)
				if appendRetryBackoff > 0 {
					clearCompTimer()
					compTimerC, stopCompTimer = newRetryTimerFn(appendRetryBackoff)
				}
			}
			return false
		}
		compNextRetry = time.Time{}
		clearCompTimer()
		return true
	}

	flushFullModelBatches := func(force bool) {
		for !modelHalted && len(entriesToBeAddedInModelSheet) >= modelBatchSize {
			if !flushModels(modelBatchSize, force) {
				break
			}
			force = true
		}
	}
	flushFullCompBatches := func(force bool) {
		for !compHalted && len(entriesToBeAddedInCompSheet) >= compBatchSize {
			if !flushComps(compBatchSize, force) {
				break
			}
			force = true
		}
	}

	for spreadsheetUpdateChan != nil {
		var activeModelTimerC, activeCompTimerC <-chan time.Time
		if modelTimerC != nil && !modelHalted && len(entriesToBeAddedInModelSheet) >= modelBatchSize {
			activeModelTimerC = modelTimerC
		}
		if compTimerC != nil && !compHalted && len(entriesToBeAddedInCompSheet) >= compBatchSize {
			activeCompTimerC = compTimerC
		}

		select {
		case data, ok := <-spreadsheetUpdateChan:
			if !ok {
				spreadsheetUpdateChan = nil
				break
			}
			if data.Model == nil {
				continue
			}
			if !modelHalted {
				entriesToBeAddedInModelSheet = addEntriesInModelUpdateListWithState(data.Model, entriesToBeAddedInModelSheet, state.models, pendingModels)
			}
			if !compHalted {
				entriesToBeAddedInCompSheet = addEntriesInCompUpdateListWithState(data.Model, data.Components, entriesToBeAddedInCompSheet, state.comps, pendingComps)
			}

			flushFullModelBatches(false)
			flushFullCompBatches(false)
		case <-activeModelTimerC:
			modelNextRetry = time.Time{}
			clearModelTimer()
			flushFullModelBatches(true)
		case <-activeCompTimerC:
			compNextRetry = time.Time{}
			clearCompTimer()
			flushFullCompBatches(true)
		}
	}

	for len(entriesToBeAddedInModelSheet) > 0 && !modelHalted {
		if !flushModels(1, true) {
			break
		}
	}
	for len(entriesToBeAddedInCompSheet) > 0 && !compHalted {
		if !flushComps(1, true) {
			break
		}
	}

	return errors.Join(modelFlushErr, compFlushErr)
}
func (mrh *RelationshipCSVHelper) UpdateRelationshipSheet(srv *sheets.Service, cred, sheetId, csvPath string) error {
	if len(mrh.UpdatedRelationships) == 0 {
		return nil
	}

	var dataToUpdate []*sheets.ValueRange

	for _, rel := range mrh.UpdatedRelationships {
		row := rel.RowIndex
		// Column O corresponds to column 15 in A1 notation (O is the 15th letter)
		rangeStr := fmt.Sprintf("Relationships!O%d", row)
		valueRange := &sheets.ValueRange{
			Range:  rangeStr,
			Values: [][]interface{}{{rel.Filename}},
		}
		dataToUpdate = append(dataToUpdate, valueRange)
	}

	batchUpdateValuesRequest := &sheets.BatchUpdateValuesRequest{
		ValueInputOption: "USER_ENTERED",
		Data:             dataToUpdate,
	}

	_, err := srv.Spreadsheets.Values.BatchUpdate(sheetId, batchUpdateValuesRequest).Context(context.Background()).Do()
	if err != nil {
		return ErrUpdateToSheet(err, sheetId)
	}
	return nil
}

func marshalAndAppendSheet[K any](srv *sheets.Service, cred, sheetId, appendRange string, values []*K, csvPath string, requiredCols []string, expectedInfo *os.FileInfo) ([][]interface{}, error) {
	sourceCols, marshalledValues, err := marshalStructToCSValuesWithHeader[K](values)
	if err != nil {
		return nil, err
	}
	if csvPath != "" {
		if appendSheetFn != nil && reflect.ValueOf(appendSheetFn).Pointer() != reflect.ValueOf(appendSheet).Pointer() {
			if err := appendSheetFn(srv, cred, sheetId, appendRange, marshalledValues, csvPath); err != nil {
				return nil, err
			}
			return marshalledValues, nil
		}
		if err := appendLocalCSVLocked(csvPath, sourceCols, marshalledValues, requiredCols, expectedInfo); err != nil {
			return nil, err
		}
		return marshalledValues, nil
	}
	if err := appendSheetFn(srv, cred, sheetId, appendRange, marshalledValues, csvPath); err != nil {
		return nil, err
	}
	return marshalledValues, nil
}

func validateRequiredCSVColumns(header, requiredCols []string, csvPath string) error {
	if len(header) == 0 {
		return fmt.Errorf("missing CSV header in %s", csvPath)
	}
	counts := make(map[string]int, len(header))
	for _, col := range header {
		key := strings.ToLower(strings.TrimSpace(col))
		if key != "" {
			counts[key]++
		}
	}
	for _, name := range requiredCols {
		key := strings.ToLower(strings.TrimSpace(name))
		switch counts[key] {
		case 0:
			return fmt.Errorf("CSV header in %s missing required column %q", csvPath, name)
		case 1:
		default:
			return fmt.Errorf("CSV header in %s contains duplicate identity column %q", csvPath, name)
		}
	}
	return nil
}

func rowIdentityKey(row []string, cols map[string]int, requiredCols []string) (string, bool) {
	parts := make([]string, len(requiredCols))
	for i, name := range requiredCols {
		colIdx, ok := cols[strings.ToLower(strings.TrimSpace(name))]
		if !ok || colIdx >= len(row) {
			return "", false
		}
		parts[i] = row[colIdx]
	}
	return strings.Join(parts, "\x00"), true
}

func ifaceRowIdentityKey(row []interface{}, cols map[string]int, requiredCols []string) (string, bool) {
	parts := make([]string, len(requiredCols))
	for i, name := range requiredCols {
		colIdx, ok := cols[strings.ToLower(strings.TrimSpace(name))]
		if !ok || colIdx >= len(row) {
			return "", false
		}
		parts[i] = fmt.Sprintf("%v", row[colIdx])
	}
	return strings.Join(parts, "\x00"), true
}

func encodeCSVRows(rows [][]interface{}) ([]byte, error) {
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	for _, row := range rows {
		stringRow := make([]string, len(row))
		for i, val := range row {
			stringRow[i] = fmt.Sprintf("%v", val)
		}
		if err := writer.Write(stringRow); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func openCSVForLockedAppend(csvPath string) (file *os.File, info os.FileInfo, pathLock *os.File, err error) {
	pathLock, err = openCSVPathLock(csvPath)
	if err != nil {
		return nil, nil, nil, err
	}
	lockFile := pathLock
	lockOwned := false
	defer func() {
		if !lockOwned {
			err = errors.Join(err, releaseCSVPathLock(lockFile))
		}
	}()

	for attempt := 0; attempt < 2; attempt++ {
		origInfo, statErr := statCSVFileFn(csvPath)
		if statErr != nil && !os.IsNotExist(statErr) {
			return nil, nil, nil, statErr
		}
		if os.IsNotExist(statErr) {
			file, err := os.OpenFile(csvPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0644)
			if err != nil {
				if os.IsExist(err) {
					continue
				}
				return nil, nil, nil, err
			}
			info, statOpenErr := file.Stat()
			if statOpenErr != nil {
				closeErr := file.Close()
				return nil, nil, nil, errors.Join(statOpenErr, closeErr)
			}
			lockOwned = true
			return file, info, pathLock, nil
		}

		file, err := os.OpenFile(csvPath, os.O_RDWR, 0644)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, nil, err
		}
		info, statOpenErr := file.Stat()
		if statOpenErr != nil {
			closeErr := file.Close()
			return nil, nil, nil, &nonRetryableAppendError{
				err: errors.Join(fmt.Errorf("cannot verify opened file identity: %w", statOpenErr), closeErr),
			}
		}
		if !os.SameFile(origInfo, info) {
			closeErr := file.Close()
			return nil, nil, nil, &nonRetryableAppendError{
				err: errors.Join(fmt.Errorf("file identity changed for %s before write", csvPath), closeErr),
			}
		}
		lockOwned = true
		return file, info, pathLock, nil
	}
	return nil, nil, nil, fmt.Errorf("destination file %s changed concurrently before open", csvPath)
}

func readCSVRecordsFromFile(file *os.File, maxRecords int) ([][]string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	reader := csv.NewReader(file)
	reader.FieldsPerRecord = -1
	var records [][]string
	for maxRecords <= 0 || len(records) < maxRecords {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

func fileHandleMissingTrailingNewline(file *os.File, size int64) (bool, error) {
	if size <= 0 {
		return false, nil
	}
	var last [1]byte
	if _, err := file.ReadAt(last[:], size-1); err != nil {
		return false, err
	}
	return last[0] != '\n', nil
}

func appendLocalCSVLocked(
	csvPath string,
	sourceCols []string,
	marshalledValues [][]interface{},
	requiredCols []string,
	expectedInfo *os.FileInfo,
) (retErr error) {
	if len(marshalledValues) == 0 {
		return nil
	}

	mu := getCSVPathMutex(csvPath)
	mu.Lock()
	defer mu.Unlock()

	file, openedInfo, pathLock, err := openCSVForLockedAppend(csvPath)
	if err != nil {
		return err
	}
	defer func() {
		if lockErr := releaseCSVPathLock(pathLock); lockErr != nil {
			retErr = &nonRetryableAppendError{err: errors.Join(retErr, lockErr)}
		}
	}()
	if err := lockCSVFileExclusive(file); err != nil {
		closeErr := file.Close()
		return errors.Join(err, closeErr)
	}
	lockedInfo, lockedStatErr := file.Stat()
	if lockedStatErr != nil {
		unlockErr := unlockCSVFile(file)
		closeErr := file.Close()
		return errors.Join(lockedStatErr, unlockErr, closeErr)
	}
	openedInfo = lockedInfo
	size := openedInfo.Size()

	if expectedInfo != nil && *expectedInfo != nil && !os.SameFile(*expectedInfo, openedInfo) {
		unlockErr := unlockCSVFile(file)
		closeErr := file.Close()
		return &nonRetryableAppendError{
			err: errors.Join(fmt.Errorf("file identity changed for %s since seeding", csvPath), unlockErr, closeErr),
		}
	}

	rowsToWrite := marshalledValues
	var prefix []byte
	if size == 0 {
		if len(sourceCols) > 0 {
			spacer := make([]interface{}, len(sourceCols))
			for i := range spacer {
				spacer[i] = ""
			}
			header := make([]interface{}, len(sourceCols))
			for i, col := range sourceCols {
				header[i] = col
			}
			rowsToWrite = make([][]interface{}, 0, len(marshalledValues)+2)
			rowsToWrite = append(rowsToWrite, spacer, header)
			rowsToWrite = append(rowsToWrite, marshalledValues...)
		}
	} else {
		records, readErr := readCSVRecordsFromFile(file, 0)
		if readErr != nil {
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			return errors.Join(readErr, unlockErr, closeErr)
		}
		headerIdx, destCols := findCSVHeaderRow(records, sourceCols)
		if err := validateRequiredCSVColumns(destCols, requiredCols, csvPath); err != nil {
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			return errors.Join(err, unlockErr, closeErr)
		}
		destColIdx := headerColumnIndex(destCols)
		existingKeys := make(map[string]bool, len(records))
		for _, rec := range records[headerIdx+1:] {
			if key, ok := rowIdentityKey(rec, destColIdx, requiredCols); ok {
				existingKeys[key] = true
			}
		}
		aligned := alignCSVRowsToHeader(sourceCols, marshalledValues, destCols)
		filtered := make([][]interface{}, 0, len(aligned))
		for _, row := range aligned {
			if key, ok := ifaceRowIdentityKey(row, destColIdx, requiredCols); ok {
				if existingKeys[key] {
					continue
				}
				existingKeys[key] = true
			}
			filtered = append(filtered, row)
		}
		if len(filtered) == 0 {
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			if unlockErr != nil || closeErr != nil {
				return &nonRetryableAppendError{err: errors.Join(unlockErr, closeErr)}
			}
			if expectedInfo != nil && *expectedInfo == nil {
				*expectedInfo = openedInfo
			}
			return nil
		}
		rowsToWrite = filtered
		needsNewline, nlErr := fileHandleMissingTrailingNewline(file, size)
		if nlErr != nil {
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			return errors.Join(nlErr, unlockErr, closeErr)
		}
		if needsNewline {
			prefix = []byte{'\n'}
		}
	}

	payload, err := encodeCSVRows(rowsToWrite)
	if err != nil {
		unlockErr := unlockCSVFile(file)
		closeErr := file.Close()
		return errors.Join(err, unlockErr, closeErr)
	}
	if len(prefix) > 0 {
		payload = append(prefix, payload...)
	}

	endOffset, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		unlockErr := unlockCSVFile(file)
		closeErr := file.Close()
		return errors.Join(err, unlockErr, closeErr)
	}

	_, writeErr := writeCSVFileFn(file, payload)
	if writeErr != nil {
		rollbackErr := truncateCSVFileFn(file, endOffset)
		unlockErr := unlockCSVFile(file)
		closeErr := file.Close()
		if rollbackErr != nil {
			return &nonRetryableAppendError{
				err: errors.Join(writeErr, unlockErr, closeErr, fmt.Errorf("rollback failed: %w", rollbackErr)),
			}
		}
		if unlockErr != nil || closeErr != nil {
			return &nonRetryableAppendError{
				err: errors.Join(writeErr, unlockErr, closeErr),
			}
		}
		return writeErr
	}

	unlockErr := unlockCSVFile(file)
	closeErr := file.Close()
	if unlockErr != nil || closeErr != nil {
		return &nonRetryableAppendError{err: errors.Join(unlockErr, closeErr)}
	}
	if expectedInfo != nil && *expectedInfo == nil {
		*expectedInfo = openedInfo
	}
	return nil
}

func updateModelsSheet(srv *sheets.Service, cred, sheetId string, values []*ModelCSV, csvPath string) error {
	return updateModelsSheetWithInfo(srv, cred, sheetId, values, csvPath, nil)
}

func updateModelsSheetWithInfo(srv *sheets.Service, cred, sheetId string, values []*ModelCSV, csvPath string, expectedInfo *os.FileInfo) error {
	if len(values) == 0 {
		if Log != nil {
			Log.Info("No models to append, skipping update")
		}
		return nil
	}

	marshalledValues, err := marshalAndAppendSheet[ModelCSV](srv, cred, sheetId, ModelsSheetAppendRange, values, csvPath, modelRequiredCols, expectedInfo)
	if err != nil {
		return err
	}
	if Log != nil {
		Log.Info("Appending", len(marshalledValues), "in the models sheet") // appendSheet or appendToCSVFile
	}
	return nil
}

func updateComponentsSheet(srv *sheets.Service, cred, sheetId string, values []*ComponentCSV, csvPath string) error {
	return updateComponentsSheetWithInfo(srv, cred, sheetId, values, csvPath, nil)
}

func updateComponentsSheetWithInfo(srv *sheets.Service, cred, sheetId string, values []*ComponentCSV, csvPath string, expectedInfo *os.FileInfo) error {
	if len(values) == 0 {
		if Log != nil {
			Log.Info("No components to append, skipping update")
		}
		return nil
	}

	if _, err := marshalAndAppendSheet[ComponentCSV](srv, cred, sheetId, ComponentsSheetAppendRange, values, csvPath, compRequiredCols, expectedInfo); err != nil {
		return err
	}

	componentNames := make([]string, 0, len(values))
	modelName := values[0].Model
	for _, comp := range values {
		componentNames = append(componentNames, comp.Component)
	}
	if Log != nil {
		Log.Infof("Successfully appended %d components for model [%s]: %s",
			len(values), modelName, strings.Join(componentNames, ", "))
	}

	return nil
}

func appendSheet(srv *sheets.Service, cred, sheetId, appendRange string, values [][]interface{}, csvPaths ...string) (retErr error) {
	if len(values) == 0 {
		return nil
	}
	var csvPath string
	if len(csvPaths) > 0 {
		csvPath = csvPaths[0]
	}
	if csvPath != "" {
		payload, err := encodeCSVRows(values)
		if err != nil {
			return err
		}

		mu := getCSVPathMutex(csvPath)
		mu.Lock()
		defer mu.Unlock()

		file, openedInfo, pathLock, err := openCSVForLockedAppend(csvPath)
		if err != nil {
			return err
		}
		defer func() {
			if lockErr := releaseCSVPathLock(pathLock); lockErr != nil {
				retErr = &nonRetryableAppendError{err: errors.Join(retErr, lockErr)}
			}
		}()
		if err := lockCSVFileExclusive(file); err != nil {
			closeErr := file.Close()
			return errors.Join(err, closeErr)
		}
		lockedInfo, lockedStatErr := file.Stat()
		if lockedStatErr != nil {
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			return errors.Join(lockedStatErr, unlockErr, closeErr)
		}
		openedInfo = lockedInfo
		size := openedInfo.Size()

		var prefix []byte
		if size > 0 {
			needsNewline, nlErr := fileHandleMissingTrailingNewline(file, size)
			if nlErr != nil {
				unlockErr := unlockCSVFile(file)
				closeErr := file.Close()
				return errors.Join(nlErr, unlockErr, closeErr)
			}
			if needsNewline {
				prefix = []byte{'\n'}
			}
		}
		if len(prefix) > 0 {
			payload = append(prefix, payload...)
		}

		endOffset, err := file.Seek(0, io.SeekEnd)
		if err != nil {
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			return errors.Join(err, unlockErr, closeErr)
		}
		_, writeErr := writeCSVFileFn(file, payload)
		if writeErr != nil {
			rollbackErr := truncateCSVFileFn(file, endOffset)
			unlockErr := unlockCSVFile(file)
			closeErr := file.Close()
			if rollbackErr != nil {
				return &nonRetryableAppendError{
					err: errors.Join(writeErr, unlockErr, closeErr, fmt.Errorf("rollback failed: %w", rollbackErr)),
				}
			}
			if unlockErr != nil || closeErr != nil {
				return &nonRetryableAppendError{
					err: errors.Join(writeErr, unlockErr, closeErr),
				}
			}
			return writeErr
		}
		unlockErr := unlockCSVFile(file)
		closeErr := file.Close()
		if unlockErr != nil || closeErr != nil {
			return &nonRetryableAppendError{err: errors.Join(unlockErr, closeErr)}
		}

		return nil
	} else {
		if srv == nil {
			return &nonRetryableAppendError{
				err: ErrAppendToSheet(fmt.Errorf("sheets service is nil"), sheetId),
			}
		}
		_, err := srv.Spreadsheets.Values.Append(sheetId, appendRange, &sheets.ValueRange{
			MajorDimension: "ROWS",
			Range:          appendRange,
			Values:         values,
		}).InsertDataOption("INSERT_ROWS").ValueInputOption("USER_ENTERED").Context(context.Background()).Do()

		if err != nil {
			return classifySheetsError(err, sheetId, appendRange, len(values))
		}
		return nil
	}
}

func marshalStructToCSValues[K any](data []*K) ([][]interface{}, error) {
	_, rows, err := marshalStructToCSValuesWithHeader(data)
	return rows, err
}

func marshalStructToCSValuesWithHeader[K any](data []*K) ([]string, [][]interface{}, error) {
	csvString, err := gocsv.MarshalString(data)
	if err != nil {
		return nil, nil, csvUtils.ErrMarshalStructToCSV(err)
	}
	csvReader := bytes.NewBufferString(csvString)
	decodedCSV, err := cuecsv.Decode(csvReader)

	if err != nil {
		return nil, nil, csvUtils.ErrMarshalStructToCSV(err)
	}

	results := make([][]interface{}, 0)
	if len(decodedCSV) == 0 {
		return nil, results, nil
	}

	header := decodedCSV[0]
	for idx, val := range decodedCSV {
		if idx == 0 {
			continue
		}
		result := make([]interface{}, 0, cap(val))
		for _, r := range val {
			result = append(result, r)
		}
		results = append(results, result)
	}
	return header, results, nil
}

func structCSVColumns[K any]() ([]string, error) {
	header, _, err := marshalStructToCSValuesWithHeader([]*K{new(K)})
	return header, err
}

func findCSVHeaderRow(records [][]string, expectedCols []string) (int, []string) {
	_ = expectedCols
	for i := 0; i < len(records) && i < 2; i++ {
		cols := headerColumnIndex(records[i])
		_, hasReg := cols["registrant"]
		_, hasModel := cols["model"]
		if hasReg && hasModel {
			return i, records[i]
		}
	}
	return -1, nil
}

func readCSVRecords(csvPath string, maxRecords int) ([][]string, error) {
	if csvPath == "" {
		return nil, nil
	}
	file, err := os.Open(csvPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = file.Close() }()

	reader := csv.NewReader(file)
	reader.FieldsPerRecord = -1
	var records [][]string
	for maxRecords <= 0 || len(records) < maxRecords {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

func alignCSVRowsToHeader(sourceCols []string, rows [][]interface{}, destCols []string) [][]interface{} {
	exactIdx := make(map[string]int, len(sourceCols))
	lowerIdx := make(map[string]int, len(sourceCols))
	for i, col := range sourceCols {
		trimmed := strings.TrimSpace(col)
		exactIdx[trimmed] = i
		lower := strings.ToLower(trimmed)
		if _, exists := lowerIdx[lower]; !exists {
			lowerIdx[lower] = i
		}
	}

	colOrder := make([]int, len(destCols))
	for i, col := range destCols {
		trimmed := strings.TrimSpace(col)
		if idx, ok := exactIdx[trimmed]; ok {
			colOrder[i] = idx
			continue
		}
		if idx, ok := lowerIdx[strings.ToLower(trimmed)]; ok {
			colOrder[i] = idx
			continue
		}
		colOrder[i] = -1
	}

	alignedRows := make([][]interface{}, len(rows))
	for r, row := range rows {
		aligned := make([]interface{}, len(destCols))
		for c, srcIdx := range colOrder {
			if srcIdx >= 0 && srcIdx < len(row) {
				aligned[c] = row[srcIdx]
			} else {
				aligned[c] = ""
			}
		}
		alignedRows[r] = aligned
	}
	return alignedRows
}

func headerColumnIndex(header []string) map[string]int {
	idx := make(map[string]int, len(header))
	for i, col := range header {
		key := strings.ToLower(strings.TrimSpace(col))
		if key != "" {
			if _, exists := idx[key]; !exists {
				idx[key] = i
			}
		}
	}
	return idx
}

func seedPersistedFromCSV[K any](csvPath string, requiredCols []string, seedRow func(cols map[string]int, row []string)) (os.FileInfo, error) {
	expectedCols, err := structCSVColumns[K]()
	if err != nil {
		return nil, err
	}
	info, statErr := statCSVFileFn(csvPath)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, nil
		}
		return nil, statErr
	}
	records, err := readCSVRecords(csvPath, 0)
	if err != nil || len(records) == 0 {
		return info, err
	}
	headerIdx, header := findCSVHeaderRow(records, expectedCols)
	if headerIdx < 0 {
		return info, nil
	}
	if err := validateRequiredCSVColumns(header, requiredCols, csvPath); err != nil {
		return info, err
	}
	cols := headerColumnIndex(header)
	for _, row := range records[headerIdx+1:] {
		seedRow(cols, row)
	}
	return info, nil
}

func seedModelsFromCSV(csvPath string, target map[string]map[string]bool) (os.FileInfo, error) {
	return seedPersistedFromCSV[ModelCSV](csvPath, modelRequiredCols, func(cols map[string]int, row []string) {
		regCol, modelCol := cols["registrant"], cols["model"]
		if regCol < len(row) && modelCol < len(row) {
			markModelInMap(target, row[regCol], row[modelCol])
		}
	})
}

func seedComponentsFromCSV(csvPath string, target map[string]map[string]map[string]bool) (os.FileInfo, error) {
	return seedPersistedFromCSV[ComponentCSV](csvPath, compRequiredCols, func(cols map[string]int, row []string) {
		regCol, modelCol, compCol := cols["registrant"], cols["model"], cols["component"]
		if regCol < len(row) && modelCol < len(row) && compCol < len(row) {
			markCompInMap(target, row[regCol], row[modelCol], row[compCol])
		}
	})
}
func GetCsv(csvDirectory string) (string, string, string, error) {
	files, err := os.ReadDir(csvDirectory)
	if err != nil {
		return "", "", "", utils.ErrReadDir(err, csvDirectory)
	}
	var modelCSVFilePath, componentCSVFilePath, relationshipCSVFilePath string

	for _, file := range files {
		filePath := filepath.Join(csvDirectory, file.Name())
		if !file.IsDir() && strings.HasSuffix(file.Name(), ".csv") {
			headers, secondRow, err := getCSVHeader(filePath)
			if err != nil {
				return "", "", "", err
			}
			if utils.FindIndexInSlice("modelDisplayName", headers) != -1 || utils.FindIndexInSlice("modelDisplayName", secondRow) != -1 {
				modelCSVFilePath = filePath
			} else if utils.FindIndexInSlice("component", headers) != -1 || utils.FindIndexInSlice("component", secondRow) != -1 {
				componentCSVFilePath = filePath
			} else if utils.FindIndexInSlice("kind", headers) != -1 || utils.FindIndexInSlice("kind", secondRow) != -1 { // Check if the file matches the relationshipCSV structure
				relationshipCSVFilePath = filePath
			}

		}
	}

	if modelCSVFilePath == "" || componentCSVFilePath == "" {
		return "", "", "", ErrCSVFileNotFound(csvDirectory)
	}
	return modelCSVFilePath, componentCSVFilePath, relationshipCSVFilePath, nil
}
func getCSVHeader(filePath string) (headers, secondRow []string, err error) {
	file, err := os.Open(filePath)
	if err != nil {
		err = utils.ErrOpenFile(filePath)
		return headers, secondRow, err
	}
	defer func() { _ = file.Close() }()

	reader := csv.NewReader(file)
	headers, err = reader.Read()
	if err != nil {
		err = csvUtils.ErrReadCSVRow(err, "header")
		return headers, secondRow, err
	}

	secondRow, err = reader.Read()
	if err != nil {
		err = csvUtils.ErrReadCSVRow(err, "second row")
		return headers, secondRow, err
	}
	return headers, secondRow, nil
}
