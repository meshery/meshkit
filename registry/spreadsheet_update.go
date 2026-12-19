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
	statCSVFileFn      = os.Stat
	writeCSVFileFn     = func(file *os.File, payload []byte) (int, error) {
		return file.Write(payload)
	}
	truncateCSVFileFn = func(file *os.File, size int64) error {
		return file.Truncate(size)
	}
	appendSheetFn = appendSheet
)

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

func isDefiniteSheetsRejection(err error) bool {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusRequestEntityTooLarge,
			http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return true
		}
	}
	return false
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
// Tracks if component sheet requires update
var RegistrantToModelsToComponentsMap = make(map[string]map[string]map[string]bool)

// registrant:model:[true/false]
// Tracks models already present in the models sheet.
var RegistrantToModelsMap = make(map[string]map[string]bool)

func ProcessModelToComponentsMap(existingComponents map[string]map[string][]ComponentCSV) {

	RegistrantToModelsToComponentsMap = make(map[string]map[string]map[string]bool, len(existingComponents))
	for registrant, models := range existingComponents {
		for model, comps := range models {
			if RegistrantToModelsToComponentsMap[registrant] == nil {
				RegistrantToModelsToComponentsMap[registrant] = make(map[string]map[string]bool)
			}
			for _, comp := range comps {
				if RegistrantToModelsToComponentsMap[registrant][model] == nil {
					RegistrantToModelsToComponentsMap[registrant][model] = make(map[string]bool)
				}
				RegistrantToModelsToComponentsMap[registrant][model][comp.Component] = true
			}
		}
	}
}

// ProcessModelToModelsMap initializes RegistrantToModelsMap from existing model sheet entries.
func ProcessModelToModelsMap(existingModels []ModelCSV) {
	RegistrantToModelsMap = make(map[string]map[string]bool, len(existingModels))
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
	defer func() {
		if spreadsheetUpdateChan != nil {
			for range spreadsheetUpdateChan {
			}
		}
	}()

	state := newPersistedIdentityState()
	syncModelsGlobal := modelCSVFilePath == ""
	syncCompsGlobal := componentCSVFilePath == ""

	if syncModelsGlobal {
		state.models = cloneModelsMap(RegistrantToModelsMap)
	} else if err := seedModelsFromCSV(modelCSVFilePath, state.models); err != nil {
		if Log != nil {
			Log.Error(err)
		}
		return err
	}

	if syncCompsGlobal {
		state.comps = cloneCompsMap(RegistrantToModelsToComponentsMap)
	} else if err := seedComponentsFromCSV(componentCSVFilePath, state.comps); err != nil {
		if Log != nil {
			Log.Error(err)
		}
		return err
	}

	entriesToBeAddedInCompSheet := []*ComponentCSV{}
	entriesToBeAddedInModelSheet := []*ModelCSV{}
	pendingModels := make(map[modelIdentityKey]bool)
	pendingComps := make(map[compIdentityKey]bool)

	var modelFlushErr, compFlushErr error
	var modelHalted, compHalted bool
	var modelNextRetry, compNextRetry time.Time

	flushModels := func(minBatch int, force bool) {
		if modelHalted || len(entriesToBeAddedInModelSheet) == 0 || len(entriesToBeAddedInModelSheet) < minBatch {
			return
		}
		if !force && !modelNextRetry.IsZero() && time.Now().Before(modelNextRetry) {
			return
		}
		var err error
		entriesToBeAddedInModelSheet, err = flushSheetBatch(
			entriesToBeAddedInModelSheet,
			minBatch,
			modelBatchSize,
			func(batch []*ModelCSV) error {
				return updateModelsSheet(srv, cred, sheetId, batch, modelCSVFilePath)
			},
			func(flushed []*ModelCSV) {
				for _, entry := range flushed {
					if entry != nil {
						delete(pendingModels, modelIdentityKey{entry.Registrant, entry.Model})
						markModelInMap(state.models, entry.Registrant, entry.Model)
						if syncModelsGlobal {
							markModelPersisted(entry.Registrant, entry.Model)
						}
					}
				}
			},
		)
		modelFlushErr = err
		if err != nil {
			if isNonRetryableAppendError(err) {
				modelHalted = true
			} else {
				modelNextRetry = time.Now().Add(appendRetryBackoff)
			}
		} else {
			modelNextRetry = time.Time{}
		}
	}

	flushComps := func(minBatch int, force bool) {
		if compHalted || len(entriesToBeAddedInCompSheet) == 0 || len(entriesToBeAddedInCompSheet) < minBatch {
			return
		}
		if !force && !compNextRetry.IsZero() && time.Now().Before(compNextRetry) {
			return
		}
		var err error
		entriesToBeAddedInCompSheet, err = flushSheetBatch(
			entriesToBeAddedInCompSheet,
			minBatch,
			compBatchSize,
			func(batch []*ComponentCSV) error {
				return updateComponentsSheet(srv, cred, sheetId, batch, componentCSVFilePath)
			},
			func(flushed []*ComponentCSV) {
				for _, entry := range flushed {
					if entry != nil {
						delete(pendingComps, compIdentityKey{entry.Registrant, entry.Model, entry.Component})
						markCompInMap(state.comps, entry.Registrant, entry.Model, entry.Component)
						if syncCompsGlobal {
							markComponentPersisted(entry.Registrant, entry.Model, entry.Component)
						}
					}
				}
			},
		)
		compFlushErr = err
		if err != nil {
			if isNonRetryableAppendError(err) {
				compHalted = true
			} else {
				compNextRetry = time.Now().Add(appendRetryBackoff)
			}
		} else {
			compNextRetry = time.Time{}
		}
	}

	for data := range spreadsheetUpdateChan {
		if data.Model == nil {
			continue
		}
		entriesToBeAddedInModelSheet = addEntriesInModelUpdateListWithState(data.Model, entriesToBeAddedInModelSheet, state.models, pendingModels)
		entriesToBeAddedInCompSheet = addEntriesInCompUpdateListWithState(data.Model, data.Components, entriesToBeAddedInCompSheet, state.comps, pendingComps)

		flushModels(modelBatchSize, false)
		flushComps(compBatchSize, false)
	}

	for len(entriesToBeAddedInModelSheet) > 0 && !modelHalted {
		flushModels(1, true)
		if modelFlushErr != nil {
			break
		}
	}
	for len(entriesToBeAddedInCompSheet) > 0 && !compHalted {
		flushComps(1, true)
		if compFlushErr != nil {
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

func marshalAndAppendSheet[K any](srv *sheets.Service, cred, sheetId, appendRange string, values []*K, csvPath string) ([][]interface{}, error) {
	sourceCols, marshalledValues, err := marshalStructToCSValuesWithHeader[K](values)
	if err != nil {
		return nil, err
	}
	rowsToWrite := marshalledValues
	if csvPath != "" {
		destCols, err := readExistingCSVHeader(csvPath, sourceCols)
		if err != nil {
			return nil, err
		}
		if len(destCols) > 0 {
			rowsToWrite = alignCSVRowsToHeader(sourceCols, marshalledValues, destCols)
		} else if len(sourceCols) > 0 && len(marshalledValues) > 0 {
			emptyOrMissing, err := isFileMissingOrEmpty(csvPath)
			if err != nil {
				return nil, err
			}
			if emptyOrMissing {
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
		}
	}
	if err := appendSheetFn(srv, cred, sheetId, appendRange, rowsToWrite, csvPath); err != nil {
		return nil, err
	}
	return marshalledValues, nil
}

func updateModelsSheet(srv *sheets.Service, cred, sheetId string, values []*ModelCSV, csvPath string) error {
	if len(values) == 0 {
		if Log != nil {
			Log.Info("No models to append, skipping update")
		}
		return nil
	}

	marshalledValues, err := marshalAndAppendSheet[ModelCSV](srv, cred, sheetId, ModelsSheetAppendRange, values, csvPath)
	if err != nil {
		return err
	}
	if Log != nil {
		Log.Info("Appending", len(marshalledValues), "in the models sheet") // appendSheet or appendToCSVFile
	}
	return nil
}

func updateComponentsSheet(srv *sheets.Service, cred, sheetId string, values []*ComponentCSV, csvPath string) error {
	if len(values) == 0 {
		if Log != nil {
			Log.Info("No components to append, skipping update")
		}
		return nil
	}

	if _, err := marshalAndAppendSheet[ComponentCSV](srv, cred, sheetId, ComponentsSheetAppendRange, values, csvPath); err != nil {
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

func appendSheet(srv *sheets.Service, cred, sheetId, appendRange string, values [][]interface{}, csvPaths ...string) error {
	if len(values) == 0 {
		return nil
	}
	var csvPath string
	if len(csvPaths) > 0 {
		csvPath = csvPaths[0]
	}
	if csvPath != "" {
		var buf bytes.Buffer
		writer := csv.NewWriter(&buf)
		for _, row := range values {
			stringRow := make([]string, len(row))
			for i, val := range row {
				stringRow[i] = fmt.Sprintf("%v", val)
			}
			if err := writer.Write(stringRow); err != nil {
				return err
			}
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			return err
		}

		origInfo, statErr := statCSVFileFn(csvPath)
		if statErr != nil && !os.IsNotExist(statErr) {
			return statErr
		}
		origExisted := statErr == nil
		var prefix []byte
		if origExisted {
			_ = os.SameFile(origInfo, origInfo)
			origSize := origInfo.Size()
			if origSize > 0 {
				if needsNewline, err := fileMissingTrailingNewline(csvPath, origSize); err != nil {
					return err
				} else if needsNewline {
					prefix = []byte{'\n'}
				}
			}
		}

		payload := buf.Bytes()
		if len(prefix) > 0 {
			payload = append(prefix, payload...)
		}

		// Open the CSV file for writing at EOF without O_APPEND so handle-based
		// Truncate rollback works on Windows as well as Unix.
		file, err := os.OpenFile(csvPath, os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		endOffset, err := file.Seek(0, io.SeekEnd)
		if err != nil {
			_ = file.Close()
			return err
		}
		openedInfo, openedStatErr := file.Stat()
		if origExisted {
			if openedStatErr != nil {
				closeErr := file.Close()
				return &nonRetryableAppendError{
					err: errors.Join(fmt.Errorf("cannot verify opened file identity: %w", openedStatErr), closeErr),
				}
			}
			if !os.SameFile(origInfo, openedInfo) {
				closeErr := file.Close()
				return &nonRetryableAppendError{
					err: errors.Join(fmt.Errorf("file identity changed for %s before write", csvPath), closeErr),
				}
			}
		}
		_, writeErr := writeCSVFileFn(file, payload)
		if writeErr != nil {
			var rollbackErr error
			var closeErr error
			if origExisted {
				rollbackErr = truncateCSVFileFn(file, endOffset)
				closeErr = file.Close()
			} else {
				closeErr = file.Close()
				pathInfo, pathStatErr := os.Stat(csvPath)
				if pathStatErr == nil {
					if openedStatErr != nil {
						rollbackErr = fmt.Errorf("cannot verify created file identity: %w", openedStatErr)
					} else if os.SameFile(openedInfo, pathInfo) {
						rollbackErr = os.Remove(csvPath)
					}
				} else if !os.IsNotExist(pathStatErr) {
					rollbackErr = pathStatErr
				}
			}
			if rollbackErr != nil {
				return &nonRetryableAppendError{
					err: errors.Join(writeErr, closeErr, fmt.Errorf("rollback failed: %w", rollbackErr)),
				}
			}
			return errors.Join(writeErr, closeErr)
		}
		if closeErr := file.Close(); closeErr != nil {
			return &nonRetryableAppendError{err: closeErr}
		}

		return nil
	} else {
		if srv == nil {
			return ErrAppendToSheet(fmt.Errorf("sheets service is nil"), sheetId)
		}
		_, err := srv.Spreadsheets.Values.Append(sheetId, appendRange, &sheets.ValueRange{
			MajorDimension: "ROWS",
			Range:          appendRange,
			Values:         values,
		}).InsertDataOption("INSERT_ROWS").ValueInputOption("USER_ENTERED").Context(context.Background()).Do()

		if err != nil {
			appendErr := ErrAppendToSheet(err, sheetId)
			if isDefiniteSheetsRejection(err) {
				return appendErr
			}
			return &nonRetryableAppendError{
				err: fmt.Errorf("uncertain append outcome for range %s (%d rows): %w", appendRange, len(values), appendErr),
			}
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

func isFileMissingOrEmpty(csvPath string) (bool, error) {
	info, err := os.Stat(csvPath)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}
	return info.Size() == 0, nil
}

func fileMissingTrailingNewline(csvPath string, size int64) (bool, error) {
	if size <= 0 {
		return false, nil
	}
	f, err := os.Open(csvPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()

	var last [1]byte
	if _, err := f.ReadAt(last[:], size-1); err != nil {
		return false, err
	}
	return last[0] != '\n', nil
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

func readExistingCSVHeader(csvPath string, expectedCols []string) ([]string, error) {
	records, err := readCSVRecords(csvPath, 2)
	if err != nil || len(records) == 0 {
		return nil, err
	}
	_, header := findCSVHeaderRow(records, expectedCols)
	return header, nil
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

func seedPersistedFromCSV[K any](csvPath string, requiredCols []string, seedRow func(cols map[string]int, row []string)) error {
	expectedCols, err := structCSVColumns[K]()
	if err != nil {
		return err
	}
	records, err := readCSVRecords(csvPath, 0)
	if err != nil || len(records) == 0 {
		return err
	}
	headerIdx, header := findCSVHeaderRow(records, expectedCols)
	if headerIdx < 0 {
		return nil
	}
	cols := headerColumnIndex(header)
	for _, name := range requiredCols {
		if _, ok := cols[name]; !ok {
			return nil
		}
	}
	for _, row := range records[headerIdx+1:] {
		seedRow(cols, row)
	}
	return nil
}

func seedModelsFromCSV(csvPath string, target map[string]map[string]bool) error {
	return seedPersistedFromCSV[ModelCSV](csvPath, []string{"registrant", "model"}, func(cols map[string]int, row []string) {
		regCol, modelCol := cols["registrant"], cols["model"]
		if regCol < len(row) && modelCol < len(row) {
			markModelInMap(target, row[regCol], row[modelCol])
		}
	})
}

func seedComponentsFromCSV(csvPath string, target map[string]map[string]map[string]bool) error {
	return seedPersistedFromCSV[ComponentCSV](csvPath, []string{"registrant", "model", "component"}, func(cols map[string]int, row []string) {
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
