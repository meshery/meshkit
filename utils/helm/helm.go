package helm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/meshery/meshkit/internal/yamlwrite"
	"github.com/meshery/meshkit/utils"
	"github.com/sirupsen/logrus"
	// gopkg.in/yaml.v3 drops a line break at the start of a text.
	"go.yaml.in/yaml/v3"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/release"
)

// namedVersions matches the versions written in a kubeVersion constraint, with
// or without a patch number.
var namedVersions = regexp.MustCompile(`v?[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`)

// fallbackKubeVersion is used when the build carries no client-go version.
const fallbackKubeVersion = "v1.34.0"

// currentKubeVersion returns the Kubernetes release of the client-go version
// this binary is built with. Helm's own library default is v1.20.0, for which
// charts render APIs that current clusters have removed.
func currentKubeVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return fallbackKubeVersion
	}
	for _, dep := range info.Deps {
		if dep.Path != "k8s.io/client-go" {
			continue
		}
		if dep.Replace != nil {
			dep = dep.Replace
		}
		return kubeVersionOfClientGo(dep.Version)
	}
	return fallbackKubeVersion
}

// kubeVersionOfClientGo maps a client-go version to its Kubernetes release:
// client-go v0.34.x is Kubernetes v1.34. A version that names no release, such
// as a v0.0.0 pseudo-version or a local replacement, gives the fallback.
func kubeVersionOfClientGo(version string) string {
	parts := strings.Split(version, ".")
	if len(parts) < 3 || parts[0] != "v0" || parts[1] == "0" {
		return fallbackKubeVersion
	}
	return "v1." + parts[1] + ".0"
}

// selectKubeVersion implements the version preference described by DryRunHelmChart.
func selectKubeVersion(constraint, requested string) (*chartutil.KubeVersion, error) {
	if requested == "" {
		requested = currentKubeVersion()
	}
	preferred, err := chartutil.ParseKubeVersion(requested)
	if err != nil {
		return nil, err
	}
	if constraint == "" || chartutil.IsCompatibleRange(constraint, preferred.Version) {
		return preferred, nil
	}

	limit, err := semver.NewVersion(preferred.Version)
	if err != nil {
		return nil, err
	}
	named := namedKubeVersions(constraint)
	best := bestKubeVersion(constraint, limit, kubeVersionCandidates(named, limit))
	if best == nil || best.Prerelease() != "" {
		// A range such as ">1.24.3 <1.25.0" allows releases but names none of them.
		if next := bestKubeVersion(constraint, limit, nextReleases(named)); next != nil {
			best = next
		}
	}
	if best == nil {
		// Nothing fits: let Helm report the incompatibility.
		return preferred, nil
	}
	// ParseKubeVersion would drop the suffix of a chart pinned to a prerelease.
	return &chartutil.KubeVersion{
		Version: "v" + best.String(),
		Major:   strconv.FormatUint(best.Major(), 10),
		Minor:   strconv.FormatUint(best.Minor(), 10),
	}, nil
}

// bestKubeVersion returns the candidate to render the chart for, or nil when the
// constraint allows none of them.
func bestKubeVersion(constraint string, limit *semver.Version, candidates []*semver.Version) *semver.Version {
	var best *semver.Version
	for _, candidate := range candidates {
		if !chartutil.IsCompatibleRange(constraint, candidate.String()) {
			continue
		}
		if best == nil || isBetterKubeVersion(candidate, best, limit) {
			best = candidate
		}
	}
	return best
}

// namedKubeVersions returns the versions written in the constraint, reading a
// missing patch number as zero.
func namedKubeVersions(constraint string) []*semver.Version {
	var versions []*semver.Version
	for _, name := range namedVersions.FindAllString(constraint, -1) {
		if named, err := semver.NewVersion(name); err == nil {
			versions = append(versions, named)
		}
	}
	return versions
}

// nextReleases returns the releases one patch and one minor after each given
// version.
func nextReleases(versions []*semver.Version) []*semver.Version {
	var next []*semver.Version
	for _, v := range versions {
		next = append(next,
			semver.New(v.Major(), v.Minor(), v.Patch()+1, "", ""),
			semver.New(v.Major(), v.Minor()+1, 0, "", ""))
	}
	return next
}

// kubeVersionCandidates returns the minors before limit at patch zero, and the
// named versions both as written and without their suffix.
func kubeVersionCandidates(named []*semver.Version, limit *semver.Version) []*semver.Version {
	// Bound the search even when a caller supplies an unusually large minor.
	const maxFallbackMinor = 255
	var candidates []*semver.Version
	for minor := min(limit.Minor(), maxFallbackMinor+1); minor > 0; minor-- {
		candidates = append(candidates, semver.New(limit.Major(), minor-1, 0, "", ""))
	}
	for _, v := range named {
		candidates = append(candidates, semver.New(v.Major(), v.Minor(), v.Patch(), "", ""), v)
	}
	return candidates
}

// isBetterKubeVersion reports whether a chart should be rendered for a over b.
// A release beats a prerelease, because template checks such as ">=1.21" are
// false for every prerelease. Then a version up to limit beats a later one, and
// the version closest to limit wins.
func isBetterKubeVersion(a, b, limit *semver.Version) bool {
	if aPre, bPre := a.Prerelease() != "", b.Prerelease() != ""; aPre != bPre {
		return bPre
	}
	aLater, bLater := a.GreaterThan(limit), b.GreaterThan(limit)
	if aLater != bLater {
		return bLater
	}
	if aLater {
		return a.LessThan(b)
	}
	return a.GreaterThan(b)
}

// DryRunHelmChart renders a chart into Kubernetes manifests without a cluster.
// It prefers kubernetesVersion as normalized by Helm. An empty value selects
// the Kubernetes minor release matching the build's client-go dependency,
// or a fallback when the build provides no usable client-go version.
//
// If the chart's kubeVersion constraint rejects that version, DryRunHelmChart
// looks at earlier minors of the same major at patch zero, starting no higher
// than minor 255, and at the versions written in the constraint, reading a
// missing patch number as zero. Of those the chart allows, it uses the newest
// one up to the preferred version, or else the closest later one. If none of
// those releases fits, it tries the next patch and the next minor after each
// written version, so ">1.24.3 <1.25.0" renders for 1.24.4 and ">1.34" for
// 1.35.0. A prerelease is used only when no release fits. If no version fits,
// Helm reports the incompatibility.
//
// It appends only hooks whose events include pre-install or post-install,
// preserving their annotations and the order Helm returns them in.
func DryRunHelmChart(chart *chart.Chart, kubernetesVersion string) ([]byte, error) {
	actconfig := new(action.Configuration)
	act := action.NewInstall(actconfig)
	act.ReleaseName = chart.Metadata.Name
	act.Namespace = "default"
	act.DryRun = true
	act.IncludeCRDs = true
	act.ClientOnly = true

	kubeVersion, err := selectKubeVersion(chart.Metadata.KubeVersion, kubernetesVersion)
	if err != nil {
		return nil, ErrDryRunHelmChart(err, chart.Name())
	}
	act.KubeVersion = kubeVersion

	rel, err := act.Run(chart, nil)
	if err != nil {
		return nil, ErrDryRunHelmChart(err, chart.Name())
	}

	// Helm returns hooks separately from the rest of the manifest. They go last,
	// as in `helm template`. Putting pre-install hooks first would move them ahead
	// of the CRDs from crds/, which Helm installs before it runs any hook.
	var manifests bytes.Buffer
	fmt.Fprintln(&manifests, strings.TrimSpace(rel.Manifest))
	for _, hook := range rel.Hooks {
		if isInstallHook(hook) {
			fmt.Fprintf(&manifests, "---\n# Source: %s\n%s\n", hook.Path, hook.Manifest)
		}
	}
	return bytes.TrimSpace(manifests.Bytes()), nil
}

// isInstallHook reports whether `helm install` creates the hook. Hooks that
// only run on upgrade, rollback, delete or test are not part of an install.
func isInstallHook(hook *release.Hook) bool {
	for _, event := range hook.Events {
		if event == release.HookPreInstall || event == release.HookPostInstall {
			return true
		}
	}
	return false
}

// Takes in the directory and converts HelmCharts/multiple manifests into a single K8s manifest
func ConvertToK8sManifest(path, kubeVersion string, w io.Writer) error {
	info, err := os.Stat(path)
	if err != nil {
		return utils.ErrReadDir(err, path)
	}
	helmChartPath := path
	if !info.IsDir() {
		helmChartPath, _ = strings.CutSuffix(path, filepath.Base(path))
	}
	if IsHelmChart(helmChartPath) {
		err := LoadHelmChart(helmChartPath, w, true, kubeVersion)
		if err != nil {
			return err
		}
		// If not a helm chart then assume k8s manifest.
		// Add introspection for compose files later on.
	} else if utils.IsYaml(path) {
		pathInfo, _ := os.Stat(path)
		if pathInfo.IsDir() {
			err := filepath.WalkDir(path, func(path string, d fs.DirEntry, _err error) error {
				err := writeToFile(w, path)
				if err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				return err
			}
		} else {
			err := writeToFile(w, path)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// writes in form of yaml files
//
// A file can hold several documents separated by "---". Each of them is
// written after a separator, so that its first document never continues the
// last one of whatever was written to w before it, such as a chart, whose
// output ends without a separator; an empty document is left out. The whole
// file is read before anything is written: if one of its documents cannot be
// parsed as a mapping, nothing is written and the error is returned, so a
// caller that logs the error and carries on never passes on part of a file.
func writeToFile(w io.Writer, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return utils.ErrReadFile(err, path)
	}

	var out bytes.Buffer
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var manifest map[string]any
		err = decoder.Decode(&manifest)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return utils.ErrWriteFile(err, path)
		}
		if manifest == nil {
			continue
		}

		byt, err := yamlwrite.Marshal(manifest, 2)
		if err != nil {
			return utils.ErrWriteFile(err, path)
		}
		out.WriteString("---\n")
		out.Write(byt)
		if !bytes.HasSuffix(byt, []byte("\n")) {
			out.WriteString("\n")
		}
	}

	if out.Len() == 0 {
		return nil
	}
	if _, err := w.Write(out.Bytes()); err != nil {
		return utils.ErrWriteFile(err, path)
	}
	return nil
}

// Exisitence of Chart.yaml/Chart.yml indicates the directory contains a helm chart
func IsHelmChart(dirPath string) bool {
	_, err := os.Stat(filepath.Join(dirPath, "Chart.yaml"))
	if err != nil {
		_, err = os.Stat(filepath.Join(dirPath, "Chart.yml"))
		if err != nil {
			return false
		}
	}
	return true
}

func LoadHelmChart(path string, w io.Writer, extractOnlyCrds bool, kubeVersion string) error {
	var errs []error
	chart, err := loader.Load(path)
	if err != nil {
		return ErrLoadHelmChart(err, path)
	}

	if !extractOnlyCrds {
		manifests, err := DryRunHelmChart(chart, kubeVersion)
		if err != nil {
			return ErrLoadHelmChart(err, path)
		}
		_, err = w.Write(manifests)
		return err
	}

	// Look for all the yaml file in the helm dir that is a CRD
	err = filepath.WalkDir(path, func(filePath string, d fs.DirEntry, err error) error {
		if err != nil {
			return ErrLoadHelmChart(err, path)
		}
		if !d.IsDir() && (strings.HasSuffix(filePath, ".yaml") || strings.HasSuffix(filePath, ".yml")) {
			data, err := os.ReadFile(filePath)
			if err != nil {
				return err
			}

			if isCRDFile(data) {
				// Helm installs the files of a crds/ directory as they are, so
				// braces there are part of the CRD, for example of a description.
				// One that only parses without its placeholders is still cleaned.
				if !isInCRDsDir(path, filePath) || validateYAML(data) != nil {
					data = RemoveHelmPlaceholders(data)
				}
				if err := validateYAML(data); err != nil {
					logrus.Warnf("skipping CRD file %s: invalid YAML after removing Helm placeholders: %v", filePath, err)
					return nil
				}
				if err := writeToWriter(w, data); err != nil {
					errs = append(errs, err)
				}
			}
		}
		return nil
	})

	if err != nil {
		errs = append(errs, err)
	}

	return utils.CombineErrors(errs, "\n")
}

// isInCRDsDir reports whether filePath is in the crds/ directory of the chart
// at chartPath or of one of its subcharts (charts/<name>/crds/). A directory
// with that name anywhere else, such as templates/crds/, holds templates.
func isInCRDsDir(chartPath, filePath string) bool {
	rel, err := filepath.Rel(chartPath, filePath)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for len(parts) > 2 && parts[0] == "charts" {
		parts = parts[2:]
	}
	return len(parts) > 1 && parts[0] == "crds"
}

// validateYAML reports whether every YAML document in data decodes into a
// mapping. Skipping CRD files that fail this check prevents one unparseable
// template from aborting component generation for the entire package.
func validateYAML(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(trimmed))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func writeToWriter(w io.Writer, data []byte) error {
	trimmedData := bytes.TrimSpace(data)

	if len(trimmedData) == 0 {
		return nil
	}

	// Check if the document already starts with separators
	startsWithSeparator := bytes.HasPrefix(trimmedData, []byte("---"))

	// If it doesn't start with ---, add one
	if !startsWithSeparator {
		if _, err := w.Write([]byte("---\n")); err != nil {
			return err
		}
	}

	if _, err := w.Write(trimmedData); err != nil {
		return err
	}

	_, err := w.Write([]byte("\n"))
	return err
}

// checks if the content is a CRD
// NOTE: kubernetes.IsCRD(manifest string) already exists however using that leads to cyclic dependency
func isCRDFile(content []byte) bool {
	str := string(content)
	return strings.Contains(str, "kind: CustomResourceDefinition")
}

// RemoveHelmPlaceholders - replaces helm templates placeholder with YAML compatible empty value
// since these templates cause YAML parsing error. It works line by line and cannot tell a
// template from text that contains braces, so only pass it files that Helm renders.
// NOTE: this is a quick fix
func RemoveHelmPlaceholders(data []byte) []byte {
	content := string(data)

	// Regular expressions to match different Helm template patterns
	// Match multiline template blocks that start with {{- and end with }}
	multilineRegex := regexp.MustCompile(`(?s){{-?\s*.*?\s*}}`)

	// Match single line template expressions
	singleLineRegex := regexp.MustCompile(`{{-?\s*[^}]*}}`)

	// Process the content line by line to maintain YAML structure
	lines := strings.Split(content, "\n")
	var processedLines []string

	for _, line := range lines {
		trimmedLine := strings.TrimSpace(line)
		if trimmedLine == "" {
			processedLines = append(processedLines, line)
			continue
		}

		// Handle multiline template blocks first
		if multilineRegex.MatchString(line) {
			// If line starts with indentation + list marker
			if listMatch := regexp.MustCompile(`^(\s*)- `).FindStringSubmatch(line); listMatch != nil {
				// Convert list item to empty map to maintain structure
				processedLines = append(processedLines, listMatch[1]+"- {}")
				continue
			}

			// If it's a value assignment with multiline template
			if valueMatch := regexp.MustCompile(`^(\s*)(\w+):\s*{{`).FindStringSubmatch(line); valueMatch != nil {
				// Preserve the key with empty map value
				processedLines = append(processedLines, valueMatch[1]+valueMatch[2]+": {}")
				continue
			}

			// For other multiline templates, replace with empty line
			processedLines = append(processedLines, "")
			continue
		}

		// Handle single line template expressions
		if singleLineRegex.MatchString(line) {
			// If line contains a key-value pair
			if keyMatch := regexp.MustCompile(`^(\s*)(\w+):\s*{{`).FindStringSubmatch(line); keyMatch != nil {
				// Preserve the key with empty string value
				processedLines = append(processedLines, keyMatch[1]+keyMatch[2]+": ")
				continue
			}

			// If line is a list item
			if listMatch := regexp.MustCompile(`^(\s*)- `).FindStringSubmatch(line); listMatch != nil {
				// Convert to empty map to maintain list structure
				processedLines = append(processedLines, listMatch[1]+"- {}")
				continue
			}

			// For standalone template expressions, remove them (includes, control statements)
			line = singleLineRegex.ReplaceAllString(line, "")
			if strings.TrimSpace(line) != "" {
				processedLines = append(processedLines, line)
			}
			continue
		}

		processedLines = append(processedLines, line)
	}

	return []byte(strings.Join(processedLines, "\n"))
}

// SanitizeHelmName - sanitizes the name of the helm chart
// Helm chart names must be lowercase and can only contain alphanumeric characters, dashes, and underscores
// Example: "My Chart" -> "my-chart"
func SanitizeHelmName(name string) string {
	if name == "" {
		return "meshery-design"
	}

	result := strings.ToLower(name)
	reg := regexp.MustCompile(`[^a-z0-9-]+`)
	result = reg.ReplaceAllString(result, "-")

	for strings.Contains(result, "--") {
		result = strings.ReplaceAll(result, "--", "-")
	}

	result = strings.Trim(result, "-")

	if result == "" {
		return "meshery-design"
	}

	const maxLength = 40
	if len(result) > maxLength {
		result = result[:maxLength]

		result = strings.Trim(result, "-")
	}

	return result
}
