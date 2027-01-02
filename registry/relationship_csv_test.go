package registry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

func TestParseRelationshipsSheet(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("relationship-csv-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	newHelper := func(t *testing.T, fixture string) *RelationshipCSVHelper {
		t.Helper()
		path := filepath.Join("testdata", fixture)
		helper, err := NewRelationshipCSVHelper("", "Relationships", 0, path)
		if err != nil {
			t.Fatal(err)
		}
		return helper
	}

	t.Run("returns a read error after parsing a relationship", func(t *testing.T) {
		helper := newHelper(t, "relationships-read-error.csv")
		err := helper.ParseRelationshipsSheet("")
		if err == nil {
			t.Fatal("expected the CSV read error after the valid relationship row")
		}
		if code := meshkiterrors.GetCode(err); code != utils.ErrReadFileCode {
			t.Fatalf("expected read error code %q, got %q: %v", utils.ErrReadFileCode, code, err)
		}
		if len(helper.Relationships) != 1 || helper.Relationships[0].Model != "kubernetes" {
			t.Fatalf("expected the relationship before the read failure, got %#v", helper.Relationships)
		}
	})

	for _, test := range []struct {
		name  string
		model string
		want  []string
	}{
		{
			name: "retains every row on successful completion",
			want: []string{"kubernetes", "istio", "kubernetes"},
		},
		{
			name:  "filters by model without dropping the last matching row",
			model: "kubernetes",
			want:  []string{"kubernetes", "kubernetes"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			helper := newHelper(t, "relationships.csv")
			if err := helper.ParseRelationshipsSheet(test.model); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(helper.Relationships))
			for _, r := range helper.Relationships {
				got = append(got, r.Model)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parsed relationships = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseRelationshipsSheetKeepsFilenamesUnderPaddedHeader(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("relationship-csv-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	helper, err := NewRelationshipCSVHelper("", "Relationships", 0, filepath.Join("testdata", "relationships-padded-header.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.ParseRelationshipsSheet(""); err != nil {
		t.Fatal(err)
	}
	if helper.filenameColumn != "F" {
		t.Errorf("filename column = %q, want %q", helper.filenameColumn, "F")
	}
	var got []string
	for _, relationship := range helper.Relationships {
		got = append(got, relationship.Filename)
	}
	if want := []string{"edge-hierarchical-inventory.json", ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("filenames = %#v, want %#v", got, want)
	}
}

func TestUpdateRelationshipSheetWritesToFilenameCell(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("relationship-csv-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	for _, test := range []struct {
		name    string
		fixture string
		model   string
		want    []string
		wantErr bool
	}{
		{
			name:    "every model",
			fixture: "relationships-filename.csv",
			want:    []string{"Relationships!F3", "Relationships!F4", "Relationships!F5"},
		},
		{
			name:    "one model after rows of another model",
			fixture: "relationships-filename.csv",
			model:   "istio",
			want:    []string{"Relationships!F4"},
		},
		{
			name:    "one model with rows of another model in between",
			fixture: "relationships-filename.csv",
			model:   "kubernetes",
			want:    []string{"Relationships!F3", "Relationships!F5"},
		},
		{
			name:    "no filename column",
			fixture: "relationships.csv",
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body sheets.BatchUpdateValuesRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				for _, data := range body.Data {
					got = append(got, data.Range)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "{}")
			}))
			defer server.Close()
			srv, err := sheets.NewService(context.Background(), option.WithEndpoint(server.URL), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}

			path := filepath.Join("testdata", test.fixture)
			helper, err := NewRelationshipCSVHelper("", "Relationships", 0, path)
			if err != nil {
				t.Fatal(err)
			}
			if err := helper.ParseRelationshipsSheet(test.model); err != nil {
				t.Fatal(err)
			}
			helper.UpdatedRelationships = helper.Relationships

			err = helper.UpdateRelationshipSheet(srv, "", "sheet-id", path)
			if test.wantErr {
				if code := meshkiterrors.GetCode(err); code != ErrUpdateToSheetCode {
					t.Fatalf("expected error code %q, got %q: %v", ErrUpdateToSheetCode, code, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("updated ranges = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestColumnName(t *testing.T) {
	for index, want := range map[int]string{-1: "", 0: "A", 13: "N", 25: "Z", 26: "AA", 51: "AZ", 52: "BA", 701: "ZZ", 702: "AAA"} {
		if got := columnName(index); got != want {
			t.Errorf("columnName(%d) = %q, want %q", index, got, want)
		}
	}
}
