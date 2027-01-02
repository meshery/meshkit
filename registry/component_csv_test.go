package registry

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils"
)

func TestParseComponentsSheet(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("component-csv-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	newHelper := func(t *testing.T, fixture string) *ComponentCSVHelper {
		t.Helper()
		path := filepath.Join("testdata", fixture)
		helper, err := NewComponentCSVHelper("", "Components", 0, path)
		if err != nil {
			t.Fatal(err)
		}
		return helper
	}

	t.Run("returns a read error after parsing a component", func(t *testing.T) {
		helper := newHelper(t, "components-read-error.csv")
		err := helper.ParseComponentsSheet("")
		if err == nil {
			t.Fatal("expected the CSV read error after the valid component row")
		}
		if code := meshkiterrors.GetCode(err); code != utils.ErrReadFileCode {
			t.Fatalf("expected read error code %q, got %q: %v", utils.ErrReadFileCode, code, err)
		}
		components := helper.Components["meshery"]["kubernetes"]
		if len(components) != 1 || components[0].Component != "Pod" {
			t.Fatalf("expected the component before the read failure, got %#v", components)
		}
	})

	for _, test := range []struct {
		name  string
		model string
		want  map[string][]string
	}{
		{
			name: "retains every row on successful completion",
			want: map[string][]string{
				"meshery/kubernetes": {"Pod", "Deployment"},
				"meshery/istio":      {"VirtualService"},
			},
		},
		{
			name:  "filters by model without dropping the last matching row",
			model: "kubernetes",
			want:  map[string][]string{"meshery/kubernetes": {"Pod", "Deployment"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			helper := newHelper(t, "components.csv")
			if err := helper.ParseComponentsSheet(test.model); err != nil {
				t.Fatal(err)
			}
			got := make(map[string][]string)
			for registrant, models := range helper.Components {
				for model, components := range models {
					for _, component := range components {
						key := registrant + "/" + model
						got[key] = append(got[key], component.Component)
					}
				}
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parsed components = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestComponentCSVHelperGetColumnsReleasesFile(t *testing.T) {
	csvPath := filepath.Join(t.TempDir(), "Components.csv")
	if err := os.WriteFile(csvPath, []byte(",,\nregistrant,model,component\nmeshery,kubernetes,Pod\n"), 0o600); err != nil {
		t.Fatalf("write components csv: %v", err)
	}

	helper, err := NewComponentCSVHelper("", "Components", 0, csvPath)
	if err != nil {
		t.Fatalf("NewComponentCSVHelper() returned error: %v", err)
	}

	cols, err := helper.GetColumns()
	if err != nil {
		t.Fatalf("GetColumns() returned error: %v", err)
	}

	want := []string{"registrant", "model", "component"}
	if !reflect.DeepEqual(cols, want) {
		t.Fatalf("GetColumns() = %#v, want %#v", cols, want)
	}

	assertCSVFilesClosed(t, "GetColumns()", csvPath)
}

func TestCSVHelpersDoNotAccumulateFileDescriptors(t *testing.T) {
	previousLog := Log
	Log = SetupLogger("csv-fd-test", false, io.Discard)
	t.Cleanup(func() { Log = previousLog })

	const iterations = 20

	tests := []struct {
		name    string
		content string
		run     func(t *testing.T, csvPath string)
	}{
		{
			name:    "ComponentCSVHelper.GetColumns",
			content: ",,\nregistrant,model,component\nmeshery,kubernetes,Pod\n",
			run: func(t *testing.T, csvPath string) {
				helper, err := NewComponentCSVHelper("", "Components", 0, csvPath)
				if err != nil {
					t.Fatalf("NewComponentCSVHelper() returned error: %v", err)
				}
				cols, err := helper.GetColumns()
				if err != nil {
					t.Fatalf("GetColumns() returned error: %v", err)
				}
				if len(cols) != 3 {
					t.Fatalf("expected 3 columns, got %d", len(cols))
				}
			},
		},
		{
			name:    "ComponentCSVHelper.ParseComponentsSheet",
			content: ",,\nregistrant,model,component\nmeshery,kubernetes,Pod\n",
			run: func(t *testing.T, csvPath string) {
				helper, err := NewComponentCSVHelper("", "Components", 0, csvPath)
				if err != nil {
					t.Fatalf("NewComponentCSVHelper() returned error: %v", err)
				}
				if err := helper.ParseComponentsSheet(""); err != nil {
					t.Fatalf("ParseComponentsSheet() returned error: %v", err)
				}
				if len(helper.Components["meshery"]["kubernetes"]) != 1 {
					t.Fatalf("expected 1 parsed component, got %d", len(helper.Components["meshery"]["kubernetes"]))
				}
			},
		},
		{
			name:    "ModelCSVHelper.ParseModelsSheet",
			content: ",,,\nregistrant,model,category,subCategory\nmeshery,kubernetes,Orchestration & Management,Scheduling & Orchestration\n",
			run: func(t *testing.T, csvPath string) {
				helper, err := NewModelCSVHelper("", "Models", 0, csvPath)
				if err != nil {
					t.Fatalf("NewModelCSVHelper() returned error: %v", err)
				}
				if err := helper.ParseModelsSheet(false, ""); err != nil {
					t.Fatalf("ParseModelsSheet() returned error: %v", err)
				}
				if len(helper.Models) != 1 {
					t.Fatalf("expected 1 parsed model, got %d", len(helper.Models))
				}
			},
		},
		{
			name:    "RelationshipCSVHelper.ParseRelationshipsSheet",
			content: ",,,,\nModel,Version,kind,type,subType\nkubernetes,v1.0.0,edge,hierarchical,inventory\n",
			run: func(t *testing.T, csvPath string) {
				helper, err := NewRelationshipCSVHelper("", "Relationships", 0, csvPath)
				if err != nil {
					t.Fatalf("NewRelationshipCSVHelper() returned error: %v", err)
				}
				if err := helper.ParseRelationshipsSheet(""); err != nil {
					t.Fatalf("ParseRelationshipsSheet() returned error: %v", err)
				}
				if len(helper.Relationships) != 1 {
					t.Fatalf("expected 1 parsed relationship, got %d", len(helper.Relationships))
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := make([]string, 0, iterations)
			for i := 0; i < iterations; i++ {
				csvPath := filepath.Join(dir, fmt.Sprintf("sheet-%d.csv", i))
				if err := os.WriteFile(csvPath, []byte(tc.content), 0o600); err != nil {
					t.Fatalf("write csv fixture %d: %v", i, err)
				}
				tc.run(t, csvPath)
				paths = append(paths, csvPath)
			}
			assertCSVFilesClosed(t, tc.name, paths...)
		})
	}
}

func assertCSVFilesClosed(t *testing.T, op string, paths ...string) {
	t.Helper()

	resolved := make(map[string]string, len(paths))
	for _, csvPath := range paths {
		resolvedPath, err := filepath.EvalSymlinks(csvPath)
		if err != nil {
			resolvedPath = csvPath
		}
		resolved[filepath.Clean(resolvedPath)] = csvPath
	}

	// Verify via procfs when supported (Linux) because Unix os.Remove unlinks open files
	// and succeeds even when descriptors remain leaked.
	if fds, err := os.ReadDir("/proc/self/fd"); err == nil {
		for _, entry := range fds {
			target, readErr := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
			if readErr != nil {
				continue
			}
			if csvPath, open := resolved[filepath.Clean(target)]; open {
				t.Fatalf("expected %s to close %s, still open at fd %s", op, csvPath, entry.Name())
			}
		}
	}

	// Keep os.Remove so Windows catches unclosed file handles directly.
	for _, csvPath := range paths {
		if err := os.Remove(csvPath); err != nil {
			t.Fatalf("expected %s to close CSV file descriptor so remove succeeds, got %v", op, err)
		}
	}
}
