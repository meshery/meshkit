package converter_test

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/meshery/meshkit/converter"
)

// Concurrent exports of designs that share a chart name and version must each
// return the chart built from their own design.
func TestHelmConverterConcurrentExportsKeepTheirOwnChart(t *testing.T) {
	data, err := os.ReadFile("./samples/edge-firewall-relationship.yml")
	if err != nil {
		t.Fatalf("Failed to read test file: %v", err)
	}
	if !strings.Contains(string(data), "name: database") {
		t.Fatalf("sample no longer contains the marker to vary")
	}

	const workers = 8
	const rounds = 6
	designs := make([]string, workers)
	markers := make([]string, workers)
	for i := range designs {
		markers[i] = fmt.Sprintf("database-export-%d", i)
		designs[i] = strings.ReplaceAll(string(data), "name: database", "name: "+markers[i])
	}

	hc := &converter.HelmConverter{}
	for round := 0; round < rounds; round++ {
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, workers)
		charts := make([]string, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				charts[i], errs[i] = hc.Convert(designs[i])
			}(i)
		}
		close(start)
		wg.Wait()

		for i := 0; i < workers; i++ {
			if errs[i] != nil {
				t.Fatalf("round %d export %d failed: %v", round, i, errs[i])
			}
			found, manifest := extractManifestFromChart([]byte(charts[i]))
			if !found {
				t.Fatalf("round %d export %d returned no manifest", round, i)
			}
			if !strings.Contains(manifest, "name: "+markers[i]+"\n") {
				t.Errorf("round %d export %d returned a chart without its own marker %q", round, i, markers[i])
			}
			for j := 0; j < workers; j++ {
				if j != i && strings.Contains(manifest, "name: "+markers[j]+"\n") {
					t.Errorf("round %d export %d returned the chart of export %d", round, i, j)
				}
			}
		}
	}
}
