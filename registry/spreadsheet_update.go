package registry

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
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

func addEntriesInCompUpdateList(modelEntry *ModelCSV, compEntries []component.ComponentDefinition, compList []*ComponentCSV) []*ComponentCSV {
	if modelEntry == nil {
		return compList
	}
	registrant := modelEntry.Registrant
	model := modelEntry.Model

	if RegistrantToModelsToComponentsMap[registrant] == nil {
		RegistrantToModelsToComponentsMap[registrant] = make(map[string]map[string]bool)
	}
	if RegistrantToModelsToComponentsMap[registrant][model] == nil {
		RegistrantToModelsToComponentsMap[registrant][model] = make(map[string]bool)
	}

	for _, comp := range compEntries {
		if !RegistrantToModelsToComponentsMap[registrant][model][comp.Component.Kind] {
			RegistrantToModelsToComponentsMap[registrant][model][comp.Component.Kind] = true
			compList = append(compList, ConvertCompDefToCompCSV(modelEntry, comp))
		}
	}

	return compList
}

func addEntriesInModelUpdateList(modelEntry *ModelCSV, modelList []*ModelCSV) []*ModelCSV {
	if modelEntry == nil {
		return modelList
	}
	registrant := modelEntry.Registrant

	if RegistrantToModelsMap[registrant] == nil {
		RegistrantToModelsMap[registrant] = make(map[string]bool)
	}
	if !RegistrantToModelsMap[registrant][modelEntry.Model] {
		RegistrantToModelsMap[registrant][modelEntry.Model] = true
		modelList = append(modelList, modelEntry)
	}

	return modelList
}

func flushSheetBatch[K any](entries []*K, minBatch int, updateFn func([]*K) error) []*K {
	if len(entries) == 0 || len(entries) < minBatch {
		return entries
	}
	if err := updateFn(entries); err != nil && Log != nil {
		Log.Error(err)
	}
	return []*K{}
}

// VerifyandUpdateSpreadsheet deduplicates model and component entries from spreadsheetUpdateChan
// and appends new rows in batches to the target Google Sheet or local CSV files.
func VerifyandUpdateSpreadsheet(cred string, wg *sync.WaitGroup, srv *sheets.Service, spreadsheetUpdateChan chan SpreadsheetData, sheetId, modelCSVFilePath, componentCSVFilePath string) {
	defer wg.Done()

	entriesToBeAddedInCompSheet := []*ComponentCSV{}
	entriesToBeAddedInModelSheet := []*ModelCSV{}

	flushModels := func(minBatch int) {
		entriesToBeAddedInModelSheet = flushSheetBatch(entriesToBeAddedInModelSheet, minBatch, func(batch []*ModelCSV) error {
			return updateModelsSheet(srv, cred, sheetId, batch, modelCSVFilePath)
		})
	}
	flushComps := func(minBatch int) {
		entriesToBeAddedInCompSheet = flushSheetBatch(entriesToBeAddedInCompSheet, minBatch, func(batch []*ComponentCSV) error {
			return updateComponentsSheet(srv, cred, sheetId, batch, componentCSVFilePath)
		})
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
	marshalledValues, err := marshalStructToCSValues[K](values)
	if err != nil {
		return nil, err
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
		// Open the CSV file in append mode, create if it doesn't exist
		file, err := os.OpenFile(csvPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		// Create a new CSV writer
		writer := csv.NewWriter(file)

		// Write each row to the CSV
		for _, row := range values {
			stringRow := make([]string, len(row))
			for i, val := range row {
				stringRow[i] = fmt.Sprintf("%v", val) // Convert each value to a string
			}

			err := writer.Write(stringRow)
			if err != nil {
				return err
			}
		}

		// Flush the writer to ensure all data is written to the file
		writer.Flush()

		// Check for any error during flush
		if err := writer.Error(); err != nil {
			return err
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
	csvString, err := gocsv.MarshalString(data)
	if err != nil {
		return nil, csvUtils.ErrMarshalStructToCSV(err)
	}
	csvReader := bytes.NewBufferString(csvString)
	decodedCSV, err := cuecsv.Decode(csvReader)

	if err != nil {
		return nil, csvUtils.ErrMarshalStructToCSV(err)
	}

	results := make([][]interface{}, 0)

	// The ouput is [ [col-names...] [row1][row2]]
	// delete the first entry i.e. [col-names..], as it contains the column names and is not required as we are concerened only with rows
	if len(decodedCSV) > 0 {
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
		return results, nil
	}

	return results, nil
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
