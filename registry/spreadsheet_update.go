package registry

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	cuecsv "cuelang.org/go/pkg/encoding/csv"
	"github.com/gocarina/gocsv"
	"github.com/meshery/meshkit/utils"
	csvUtils "github.com/meshery/meshkit/utils/csv"
	"github.com/meshery/schemas/models/v1beta3/component"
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
)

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
	if registrant == "" && model == "" {
		return
	}
	if RegistrantToModelsMap[registrant] == nil {
		RegistrantToModelsMap[registrant] = make(map[string]bool)
	}
	RegistrantToModelsMap[registrant][model] = true
}

func markComponentPersisted(registrant, model, compKind string) {
	if RegistrantToModelsToComponentsMap[registrant] == nil {
		RegistrantToModelsToComponentsMap[registrant] = make(map[string]map[string]bool)
	}
	if RegistrantToModelsToComponentsMap[registrant][model] == nil {
		RegistrantToModelsToComponentsMap[registrant][model] = make(map[string]bool)
	}
	RegistrantToModelsToComponentsMap[registrant][model][compKind] = true
}

func addEntriesInCompUpdateList(modelEntry *ModelCSV, compEntries []component.ComponentDefinition, compList []*ComponentCSV) []*ComponentCSV {
	if modelEntry == nil {
		return compList
	}
	registrant := modelEntry.Registrant
	model := modelEntry.Model

	pending := make(map[string]bool, len(compList))
	for _, existing := range compList {
		if existing != nil && existing.Registrant == registrant && existing.Model == model {
			pending[existing.Component] = true
		}
	}

	persisted := RegistrantToModelsToComponentsMap[registrant][model]
	for _, comp := range compEntries {
		kind := comp.Component.Kind
		if persisted[kind] || pending[kind] {
			continue
		}
		pending[kind] = true
		compList = append(compList, ConvertCompDefToCompCSV(modelEntry, comp))
	}

	return compList
}

func addEntriesInModelUpdateList(modelEntry *ModelCSV, modelList []*ModelCSV) []*ModelCSV {
	if modelEntry == nil {
		return modelList
	}
	if RegistrantToModelsMap[modelEntry.Registrant][modelEntry.Model] {
		return modelList
	}
	for _, existing := range modelList {
		if existing != nil && existing.Registrant == modelEntry.Registrant && existing.Model == modelEntry.Model {
			return modelList
		}
	}

	return append(modelList, modelEntry)
}

func flushSheetBatch[K any](entries []*K, minBatch int, updateFn func([]*K) error, onSuccess func([]*K)) ([]*K, error) {
	if len(entries) == 0 || len(entries) < minBatch {
		return entries, nil
	}
	if err := updateFn(entries); err != nil {
		if Log != nil {
			Log.Error(err)
		}
		return entries, err
	}
	if onSuccess != nil {
		onSuccess(entries)
	}
	return []*K{}, nil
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
	if err := seedModelsFromCSV(modelCSVFilePath); err != nil {
		if Log != nil {
			Log.Error(err)
		}
		return err
	}
	if err := seedComponentsFromCSV(componentCSVFilePath); err != nil {
		if Log != nil {
			Log.Error(err)
		}
		return err
	}

	entriesToBeAddedInCompSheet := []*ComponentCSV{}
	entriesToBeAddedInModelSheet := []*ModelCSV{}
	var modelFlushErr, compFlushErr error

	flushModels := func(minBatch int) {
		if len(entriesToBeAddedInModelSheet) == 0 || len(entriesToBeAddedInModelSheet) < minBatch {
			return
		}
		var err error
		entriesToBeAddedInModelSheet, err = flushSheetBatch(
			entriesToBeAddedInModelSheet,
			minBatch,
			func(batch []*ModelCSV) error {
				return updateModelsSheet(srv, cred, sheetId, batch, modelCSVFilePath)
			},
			func(flushed []*ModelCSV) {
				for _, entry := range flushed {
					if entry != nil {
						markModelPersisted(entry.Registrant, entry.Model)
					}
				}
			},
		)
		modelFlushErr = err
	}
	flushComps := func(minBatch int) {
		if len(entriesToBeAddedInCompSheet) == 0 || len(entriesToBeAddedInCompSheet) < minBatch {
			return
		}
		var err error
		entriesToBeAddedInCompSheet, err = flushSheetBatch(
			entriesToBeAddedInCompSheet,
			minBatch,
			func(batch []*ComponentCSV) error {
				return updateComponentsSheet(srv, cred, sheetId, batch, componentCSVFilePath)
			},
			func(flushed []*ComponentCSV) {
				for _, entry := range flushed {
					if entry != nil {
						markComponentPersisted(entry.Registrant, entry.Model, entry.Component)
					}
				}
			},
		)
		compFlushErr = err
	}

	for data := range spreadsheetUpdateChan {
		if data.Model == nil {
			continue
		}
		entriesToBeAddedInModelSheet = addEntriesInModelUpdateList(data.Model, entriesToBeAddedInModelSheet)
		entriesToBeAddedInCompSheet = addEntriesInCompUpdateList(data.Model, data.Components, entriesToBeAddedInCompSheet)

		flushModels(modelBatchSize)
		flushComps(compBatchSize)
	}

	flushModels(1)
	flushComps(1)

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
	if csvPath != "" {
		destCols, err := readExistingCSVHeader(csvPath, sourceCols)
		if err != nil {
			return nil, err
		}
		if len(destCols) > 0 {
			marshalledValues = alignCSVRowsToHeader(sourceCols, marshalledValues, destCols)
		}
	}
	if err := appendSheet(srv, cred, sheetId, appendRange, marshalledValues, csvPath); err != nil {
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

		origInfo, statErr := os.Stat(csvPath)
		origExisted := statErr == nil
		var origSize int64
		var prefix []byte
		if origExisted {
			origSize = origInfo.Size()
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

		// Open the CSV file in append mode, create if it doesn't exist
		file, err := os.OpenFile(csvPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(payload)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			if !origExisted {
				_ = os.Remove(csvPath)
			} else {
				_ = os.Truncate(csvPath, origSize)
			}
			if writeErr != nil {
				return writeErr
			}
			return closeErr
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
			return ErrAppendToSheet(err, sheetId)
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
	return last[0] != '\n' && last[0] != '\r', nil
}

func findCSVHeaderRow(records [][]string, expectedCols []string) (int, []string) {
	expected := make(map[string]bool, len(expectedCols))
	for _, col := range expectedCols {
		trimmed := strings.TrimSpace(col)
		if trimmed != "" {
			expected[strings.ToLower(trimmed)] = true
		}
	}

	minMatches := 2
	if len(expected) < minMatches {
		minMatches = len(expected)
	}

	bestIdx := -1
	bestScore := 0
	for i := 0; i < len(records) && i < 2; i++ {
		score := 0
		for _, cell := range records[i] {
			trimmed := strings.TrimSpace(cell)
			if trimmed != "" && expected[strings.ToLower(trimmed)] {
				score++
			}
		}
		if score >= minMatches && score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx == -1 {
		return -1, nil
	}
	return bestIdx, records[bestIdx]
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

func seedModelsFromCSV(csvPath string) error {
	return seedPersistedFromCSV[ModelCSV](csvPath, []string{"registrant", "model"}, func(cols map[string]int, row []string) {
		regCol, modelCol := cols["registrant"], cols["model"]
		if regCol < len(row) && modelCol < len(row) {
			markModelPersisted(row[regCol], row[modelCol])
		}
	})
}

func seedComponentsFromCSV(csvPath string) error {
	return seedPersistedFromCSV[ComponentCSV](csvPath, []string{"registrant", "model", "component"}, func(cols map[string]int, row []string) {
		regCol, modelCol, compCol := cols["registrant"], cols["model"], cols["component"]
		if regCol < len(row) && modelCol < len(row) && compCol < len(row) {
			markComponentPersisted(row[regCol], row[modelCol], row[compCol])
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
