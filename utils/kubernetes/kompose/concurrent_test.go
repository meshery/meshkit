package kompose

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func TestConvertConcurrent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	if err := os.Mkdir(filepath.Join(home, ".meshery"), 0700); err != nil {
		t.Fatal(err)
	}

	logger := logrus.StandardLogger()
	originalExit := logger.ExitFunc
	t.Cleanup(func() { logger.ExitFunc = originalExit })
	sentinelCalled := false
	logger.ExitFunc = func(int) { sentinelCalled = true }

	start := make(chan struct{})
	var conversions sync.WaitGroup
	for i := range 8 {
		conversions.Go(func() {
			name := fmt.Sprintf("compose-%d", i)
			manifest := fmt.Sprintf("services:\n  %s:\n    image: nginx\n    ports: [\"80:80\"]\n", name)
			<-start
			result, err := Convert(DockerComposeFile(manifest))
			if err != nil {
				t.Errorf("Convert(%s): %v", name, err)
				return
			}

			want := map[string]string{
				"Deployment":    name,
				"Service":       name,
				"NetworkPolicy": "meshery-default",
			}
			got := make(map[string]string)
			decoder := yaml.NewYAMLOrJSONDecoder(strings.NewReader(result), 4096)
			for {
				var resource struct {
					Kind     string `json:"kind"`
					Metadata struct {
						Name string `json:"name"`
					} `json:"metadata"`
				}
				err := decoder.Decode(&resource)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("Decode(%s): %v", name, err)
					return
				}
				if _, duplicate := got[resource.Kind]; duplicate {
					t.Errorf("Convert(%s) returned an extra %s %s", name, resource.Kind, resource.Metadata.Name)
				}
				got[resource.Kind] = resource.Metadata.Name
			}
			if !maps.Equal(got, want) {
				t.Errorf("Convert(%s) returned resources %v, want %v", name, got, want)
			}
		})
	}
	close(start)
	conversions.Wait()

	for _, file := range []string{"temp.data", ".env", "result.yaml"} {
		if _, err := os.Stat(filepath.Join(home, ".meshery", file)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s was not removed: %v", file, err)
		}
	}
	logger.ExitFunc(0)
	if !sentinelCalled {
		t.Error("Logrus exit handler was not restored")
	}
}
