package generators

import (
	"reflect"
	"testing"

	"github.com/meshery/meshkit/generators/github"
)

func TestNewGeneratorWithOptions(t *testing.T) {
	tests := []struct {
		name        string
		registrant  string
		url         string
		packageName string
		opts        GeneratorOptions
		wantRec     bool
		wantDepth   int
		wantExt     []string
	}{
		{
			name:        "Github Recursive",
			registrant:  "github",
			url:         "https://github.com/owner/repo",
			packageName: "test",
			opts: GeneratorOptions{
				Recursive:  true,
				MaxDepth:   5,
				Extensions: []string{".yaml", ".yml"},
			},
			wantRec:   true,
			wantDepth: 5,
			wantExt:   []string{".yaml", ".yml"},
		},
		{
			name:        "Github Default",
			registrant:  "github",
			url:         "https://github.com/owner/repo",
			packageName: "test",
			opts: GeneratorOptions{
				Recursive: false,
				MaxDepth:  0,
			},
			wantRec:   false,
			wantDepth: 0,
			wantExt:   []string{".yaml", ".yml", ".json", ".tgz", ".tar.gz", ".zip"},
		},
		{
			name:        "Github Explicit Empty Extensions",
			registrant:  "github",
			url:         "https://github.com/owner/repo",
			packageName: "test",
			opts: GeneratorOptions{
				Recursive:  true,
				Extensions: []string{},
			},
			wantRec:   true,
			wantDepth: 0,
			wantExt:   []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pm, err := NewGeneratorWithOptions(tt.registrant, tt.url, tt.packageName, tt.opts)
			if err != nil {
				t.Fatalf("NewGeneratorWithOptions() error = %v", err)
			}

			if ghpm, ok := pm.(github.GitHubPackageManager); ok {
				if ghpm.Recursive != tt.wantRec {
					t.Errorf("NewGeneratorWithOptions() Recursive = %v, want %v", ghpm.Recursive, tt.wantRec)
				}
				if ghpm.MaxDepth != tt.wantDepth {
					t.Errorf("NewGeneratorWithOptions() MaxDepth = %v, want %v", ghpm.MaxDepth, tt.wantDepth)
				}
				if !reflect.DeepEqual(ghpm.Extensions, tt.wantExt) {
					t.Errorf("NewGeneratorWithOptions() Extensions = %v, want %v", ghpm.Extensions, tt.wantExt)
				}
			} else {
				t.Errorf("NewGeneratorWithOptions() returned unexpected type")
			}
		})
	}
}

func TestNewGenerator(t *testing.T) {
	// option-free constructor should enable recursion by default (issue #726)
	pm, err := NewGenerator("github", "https://github.com/owner/repo", "test")
	if err != nil {
		t.Fatalf("NewGenerator() err = %v", err)
	}

	ghpm, ok := pm.(github.GitHubPackageManager)
	if !ok {
		t.Fatalf("unexpected package manager type: %T", pm)
	}

	if !ghpm.Recursive {
		t.Errorf("expected Recursive=true by default, got %v", ghpm.Recursive)
	}

	wantExt := []string{".yaml", ".yml", ".json", ".tgz", ".tar.gz", ".zip"}
	if !reflect.DeepEqual(ghpm.Extensions, wantExt) {
		t.Errorf("expected Extensions=%v by default, got %v", wantExt, ghpm.Extensions)
	}
}
