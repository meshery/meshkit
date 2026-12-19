package registry

import (
	"bytes"
	stdcsv "encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/meshery/meshkit/encoding"
	"github.com/meshery/meshkit/files"
	"github.com/meshery/meshkit/schema"
	"github.com/meshery/meshkit/utils"
	"github.com/meshery/meshkit/utils/csv"
	_rel "github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1/model"
)

const rowIndex = 1

type RelationshipCSVHelper struct {
	SpreadsheetID        int64
	SpreadsheetURL       string
	Title                string
	CSVPath              string
	Relationships        []RelationshipCSV
	UpdatedRelationships []RelationshipCSV
}

type RelationshipCSV struct {
	RowIndex          int    `json:"-" csv:"-"`
	Model             string `json:"Model" csv:"Model"`
	Version           string `json:"Version" csv:"Version"`
	KIND              string `json:"kind" csv:"kind"`
	Type              string `json:"type" csv:"type"`
	Status            string `json:"status" csv:"status"`
	SubType           string `json:"subType" csv:"subType"`
	PublishToRegistry string `json:"PublishToRegistry" csv:"PublishToRegistry"`
	Description       string `json:"metadata.description" csv:"metadata.description"`
	IsAnnotation      string `json:"metadata.isAnnotation" csv:"metadata.isAnnotation"`
	Styles            string `json:"metadata.styles" csv:"metadata.styles"`
	EvalPolicy        string `json:"evalPolicy" csv:"evalPolicy"`
	Selector          string `json:"selector" csv:"selector"`
	Filename          string `json:"filename" csv:"filename"`
}

func NewRelationshipCSVHelper(sheetURL, spreadsheetName string, spreadsheetID int64, localCsvPath string) (*RelationshipCSVHelper, error) {
	var csvPath string
	if localCsvPath == "" {
		dirPath := filepath.Join(utils.GetHome(), ".meshery", "content")
		err := os.MkdirAll(dirPath, 0755)
		if err != nil {
			return nil, utils.ErrCreateDir(err, dirPath)
		}
		csvPath = filepath.Join(dirPath, "relationships.csv")

		sheetURL, err = DownloadCSVAndGetDownloadURL(sheetURL, csvPath, spreadsheetID)
		if err != nil {
			return nil, err
		}
	} else {
		csvPath = localCsvPath
	}

	return &RelationshipCSVHelper{
		SpreadsheetID:  spreadsheetID,
		SpreadsheetURL: sheetURL,
		Title:          spreadsheetName,
		CSVPath:        csvPath,
		Relationships:  []RelationshipCSV{},
	}, nil
}

// isHeaderOnlyRelationshipsCSV reports whether the file holds only the
// relationships header row. The single record must carry the leading
// relationships columns (Model, Version, kind, type, subType), not just
// "kind": a lone data row whose Model value happens to be "kind" would
// otherwise pass. A data row without a header keeps the parser error
// behavior instead of silently parsing to zero relationships. Read
// failures other than EOF report false for the same reason.
func isHeaderOnlyRelationshipsCSV(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()

	reader := stdcsv.NewReader(file)
	header, err := reader.Read()
	if err != nil {
		return false
	}
	for _, column := range []string{"Model", "Version", "kind", "type", "subType"} {
		if utils.FindIndexInSlice(column, header) == -1 {
			return false
		}
	}
	_, err = reader.Read()
	return errors.Is(err, io.EOF)
}

func (mrh *RelationshipCSVHelper) ParseRelationshipsSheet(modelName string) error {
	if isHeaderOnlyRelationshipsCSV(mrh.CSVPath) {
		// A header-only relationships file (exported before any
		// relationship exists) has no data rows and no second header
		// row for the parser to read columns from. It parses to zero
		// relationships instead of failing generation.
		return nil
	}
	// Each row must be consumed before the parser can signal completion.
	ch := make(chan RelationshipCSV)
	errorChan := make(chan error, 1)
	csvReader, err := csv.NewCSVParser[RelationshipCSV](mrh.CSVPath, rowIndex, nil, func(_ []string, _ []string) bool {
		return true
	})

	if err != nil {
		return files.ErrFileRead(err)
	}

	rowIndex := 3 //first 2 are headers
	currentRow := rowIndex

	go func() {
		defer close(errorChan)
		Log.Info("Parsing Relationships...")

		err := csvReader.Parse(ch, errorChan)
		if err != nil {
			errorChan <- err
		}
	}()

	var parseErr error
	for {
		select {
		case data := <-ch:
			if modelName != "" && data.Model != modelName {
				continue
			}
			data.RowIndex = currentRow
			currentRow++
			mrh.Relationships = append(mrh.Relationships, data)
		case err, open := <-errorChan:
			// Parse cancels its context before returning its error. Wait for
			// the producer to finish forwarding errors before returning.
			if !open {
				return parseErr
			}
			parseErr = err
		}
	}
}

func ProcessRelationships(relationshipCSVHelper *RelationshipCSVHelper, spreadsheetUpdateChan chan RelationshipCSV, path string) {
	if path == "" {
		path = "../../meshery/models"
	}
	for _, relationship := range relationshipCSVHelper.Relationships {
		var versions []string
		if relationship.Version == "*" {

			modelBasePath := filepath.Join(path, relationship.Model)

			dirs, err := os.ReadDir(modelBasePath)
			if err != nil {
				err = utils.ErrReadDir(err, modelBasePath)
				Log.Error(err)
				continue
			}

			for _, dir := range dirs {
				if dir.IsDir() {
					versions = append(versions, dir.Name())
				}
			}

			if len(versions) == 0 {
				continue
			}
		} else {
			versions = []string{relationship.Version}
		}

		for _, version := range versions {
			if relationship.Model == "" {
				continue
			}
			// skip relationships that are not ready to be published
			if utils.ReplaceSpacesAndConvertToLowercase(relationship.PublishToRegistry) == "false" {
				Log.Infof("Skipping relationship %s as it is not ready to be published", path)
				continue
			}

			var rel _rel.RelationshipDefinition
			rel.SchemaVersion = schema.RelationshipSchemaVersionV1Beta2
			rel.Kind = _rel.RelationshipDefinitionKind(utils.ReplaceSpacesWithHyphenAndConvertToLowercase(relationship.KIND))
			rel.RelationshipType = utils.ReplaceSpacesWithHyphenAndConvertToLowercase(relationship.Type)
			rel.SubType = utils.ReplaceSpacesWithHyphenAndConvertToLowercase(relationship.SubType)
			rel.EvaluationQuery = &relationship.EvalPolicy
			rel.Status = (*_rel.RelationshipDefinitionStatus)(&relationship.Status)

			rel.Version = "v1.0.0"
			rel.Model = model.ModelReference{
				Name:  relationship.Model,
				Model: model.Model{Version: version},
			}

			var styles _rel.RelationshipDefinitionMetadataStyles

			if relationship.Styles != "" {
				err := encoding.Unmarshal([]byte(relationship.Styles), &styles)
				if err != nil {
					Log.Error(err)
					continue
				}
				if rel.Metadata == nil {
					rel.Metadata = &_rel.RelationshipMetadata{}
				}
			}
			annotation := false
			if utils.ReplaceSpacesAndConvertToLowercase(relationship.IsAnnotation) == "true" {
				annotation = true
			}
			rel.Metadata = &_rel.RelationshipMetadata{
				Description:  &relationship.Description,
				IsAnnotation: &annotation,
				Styles:       &styles,
			}

			var selectorSet _rel.SelectorSet
			if relationship.Selector != "" {
				err := encoding.Unmarshal([]byte(relationship.Selector), &selectorSet)
				if err != nil {
					Log.Error(err)
					continue
				}
				rel.Selectors = &selectorSet
			}

			filenameGenerated := false
			if relationship.Filename == "" {
				relationship.Filename = fmt.Sprintf("%s-%s-%s-%s.json", rel.Kind, rel.RelationshipType, rel.SubType, utils.GetRandomAlphabetsOfDigit(5))
				filenameGenerated = true
			}

			fullPath, err := ConstructRelationshipPath(relationship.Model, version, rel.Version, path, relationship.Filename)
			if err != nil {
				Log.Error(err)
				continue
			}

			// Call the separate function to handle file operations
			fileUpdated, err := HandleRelationshipFile(fullPath, rel)
			if err != nil {
				Log.Error(ErrUpdateRelationshipFile(err))
				continue
			}

			if fileUpdated {
				Log.Info(fmt.Sprintf("Relationship written to %s", fullPath))
			} else {
				Log.Info(fmt.Sprintf("No changes detected in %s, skipping write.", fullPath))
			}

			if filenameGenerated {
				spreadsheetUpdateChan <- relationship
			}
		}
	}
}

func ConstructRelationshipPath(modelName, version, defVersion, outputLocation, filename string) (string, error) {
	basePath := fmt.Sprintf("%s/%s/%s/%s", outputLocation, modelName, version, defVersion)
	if _, err := os.Stat(basePath); os.IsNotExist(err) {
		return "", err
	}

	fullPath := filepath.Join(basePath, "relationships", filename)
	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(fullPath), os.ModePerm); err != nil {
			return "", err
		}
	}
	return fullPath, nil
}

// HandleRelationshipFile checks if the file exists and compares its content.
// It writes the new data only if the file doesn't exist or the contents differ.
// Returns true if the file was written or updated, false if no changes were made.
func HandleRelationshipFile(filePath string, rel _rel.RelationshipDefinition) (bool, error) {
	newData, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return false, err
	}

	if _, err := os.Stat(filePath); err == nil {
		existingData, err := os.ReadFile(filePath)
		if err != nil {
			return false, err
		}

		if bytes.Equal(existingData, newData) {
			return false, nil
		} else {
			err = os.WriteFile(filePath, newData, 0644)
			if err != nil {
				return false, err
			}
			return true, nil
		}
	} else if os.IsNotExist(err) {
		err = os.WriteFile(filePath, newData, 0644)
		if err != nil {
			return false, err
		}
		return true, nil
	} else {
		return false, err
	}
}
