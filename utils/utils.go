package utils

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/meshery/meshkit/internal/yamlwrite"
	"github.com/meshery/meshkit/logger"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"

	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fileWriter interface {
	Write([]byte) (int, error)
	WriteString(string) (int, error)
	Close() error
}

var (
	createWritableFile = func(path string) (fileWriter, error) {
		return os.Create(path)
	}
	openWritableFile = func(path string, flag int, perm os.FileMode) (fileWriter, error) {
		return os.OpenFile(path, flag, perm)
	}
	jsonMarshal       = json.Marshal
	jsonMarshalIndent = json.MarshalIndent
	tarHeaderForFile  = tar.FileInfoHeader
	relativePath      = filepath.Rel
	copyToTarWriter   = io.Copy
	currentUser       = user.Current
)

// transforms the keys of a Map recursively with the given transform function
func TransformMapKeys(input map[string]interface{}, transformFunc func(string) string) map[string]interface{} {
	output := make(map[string]interface{})
	for k, v := range input {
		transformedKey := transformFunc(k)
		value, ok := v.(map[string]interface{})
		if !ok {
			output[transformedKey] = v
		} else {
			output[transformedKey] = TransformMapKeys(value, transformFunc)
		}
	}
	return output
}

// Deprecated: Use Unmarshal from encoding package.
// TODO: Replace the usages from all projects.
func Unmarshal(obj string, result interface{}) error {
	obj = strings.TrimSpace(obj)
	err := json.Unmarshal([]byte(obj), result)
	if err != nil {
		if e, ok := err.(*json.SyntaxError); ok {
			return ErrUnmarshalSyntax(err, e.Offset)
		}
		if e, ok := err.(*json.UnmarshalTypeError); ok {
			return ErrUnmarshalType(err, e.Value)
		}
		if e, ok := err.(*json.UnsupportedTypeError); ok {
			return ErrUnmarshalUnsupportedType(err, e.Type)
		}
		if e, ok := err.(*json.UnsupportedValueError); ok {
			return ErrUnmarshalUnsupportedValue(err, e.Value)
		}
		if e, ok := err.(*json.InvalidUnmarshalError); ok {
			return ErrUnmarshalInvalid(err, e.Type)
		}
		return ErrUnmarshal(err)
	}
	return nil
}

// getBool function returns the boolean config data
func GetBool(key string) (bool, error) {
	enabled, err := strconv.ParseBool(key)
	if err != nil {
		return false, ErrGetBool(key, err)
	}

	return enabled, nil
}

func StrConcat(s ...string) string {
	var buf strings.Builder

	for _, str := range s {
		buf.WriteString(str)
	}
	return buf.String()
}

func Marshal(obj interface{}) (string, error) {
	result, err := jsonMarshal(obj)
	if err != nil {
		return " ", ErrMarshal(err)
	}
	return string(result), nil
}

func Filepath() string {
	_, fn, line, _ := runtime.Caller(0)

	return fmt.Sprintf("file: %s, line: %d", fn, line)
}

func DownloadFile(filepath string, url string) error {
	// Get the data
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != 200 {
		return fmt.Errorf("failed to get the file %d status code for %s file", resp.StatusCode, url)
	}

	// Create the file
	out, err := os.Create(filepath)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	// Write the body to file
	_, err = io.Copy(out, resp.Body)
	return err
}

// GetHome returns the home path
func GetHome() string {
	usr, err := currentUser()
	if err != nil || usr == nil {
		// The user ID has no passwd entry, for example in a container started
		// with an arbitrary one, so the home directory from the environment is
		// all that is left to go by.
		home, _ := os.UserHomeDir()
		return home
	}
	return usr.HomeDir
}

// CreateFile creates a file with the given content on the given location with
// the given filename
func CreateFile(contents []byte, filename string, location string) error {
	// Create file in -rw-r--r-- mode
	fd, err := openWritableFile(filepath.Join(location, filename), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}

	if _, err = fd.Write(contents); err != nil {
		_ = fd.Close()
		return err
	}

	if err = fd.Close(); err != nil {
		return err
	}

	return nil
}

// ReadFileSource supports "http", "https" and "file" protocols.
// it takes in the location as a uri and returns the contents of
// file as a string.
func ReadFileSource(uri string) (string, error) {
	if strings.HasPrefix(uri, "http") {
		return ReadRemoteFile(uri)
	}
	if strings.HasPrefix(uri, "file") {
		return ReadLocalFile(uri)
	}

	return "", ErrInvalidProtocol
}

// ReadRemoteFile takes in the location of a remote file
// in the format 'http://location/of/file' or 'https://location/file'
// and returns the content of the file if the location is valid and
// no error occurs. A 404 answer returns ErrRemoteFileNotFound and any other
// non-2xx answer returns ErrReadingRemoteFile.
func ReadRemoteFile(url string) (string, error) {
	response, err := http.Get(url)
	if err != nil {
		return " ", err
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusNotFound {
		return " ", ErrRemoteFileNotFound(url)
	}
	// Any other non-2xx answer (403, 500, ...) is an error page, not the file.
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return " ", ErrReadingRemoteFile(fmt.Errorf("unexpected status %d from %s", response.StatusCode, url))
	}

	buf := new(bytes.Buffer)
	_, err = io.Copy(buf, response.Body)
	if err != nil {
		return " ", ErrReadingRemoteFile(err)
	}

	return buf.String(), nil
}

// ReadLocalFile takes in the location of a local file
// in the format `file://location/of/file` and returns
// the content of the file if the path is valid and no
// error occurs
func ReadLocalFile(location string) (string, error) {
	// remove the protocol prefix
	location = strings.TrimPrefix(location, "file://")

	// Need to support variable file locations hence
	// #nosec
	data, err := os.ReadFile(location)
	if err != nil {
		return "", ErrReadingLocalFile(err)
	}

	return string(data), nil
}

// releaseTagLookupTimeout bounds a lookup whose context carries no deadline.
const releaseTagLookupTimeout = 30 * time.Second

// Gets the latest stable release tags from github for a given org name and repo name(in that org) in sorted order.
// It delegates to GetLatestReleaseTagsSortedContext with a background context, so it is also bound by the 30 second limit.
func GetLatestReleaseTagsSorted(org string, repo string) ([]string, error) {
	return GetLatestReleaseTagsSortedContext(context.Background(), org, repo)
}

// GetLatestReleaseTagsSortedContext is GetLatestReleaseTagsSorted bound to ctx.
// A ctx without a deadline gets a 30 second limit.
func GetLatestReleaseTagsSortedContext(ctx context.Context, org string, repo string) ([]string, error) {
	return getReleaseTagsSorted(ctx, "https://github.com/"+org+"/"+repo+"/releases")
}

func getReleaseTagsSorted(ctx context.Context, url string) ([]string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, releaseTagLookupTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, ErrGettingLatestReleaseTag(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, ErrGettingLatestReleaseTag(err)
	}
	defer safeClose(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, ErrGettingLatestReleaseTag(fmt.Errorf("unable to get latest release tag"))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, ErrGettingLatestReleaseTag(err)
	}
	re := regexp.MustCompile("/releases/tag/(.*?)\"")
	releases := re.FindAllString(string(body), -1)
	if len(releases) == 0 {
		return nil, ErrGettingLatestReleaseTag(errors.New("no release found in this repository"))
	}
	var versions []string
	for _, rel := range releases {
		latest := strings.ReplaceAll(rel, "/releases/tag/", "")
		latest = strings.ReplaceAll(latest, "\"", "")
		versions = append(versions, latest)
	}
	versions = SortDottedStringsByDigits(versions)
	return versions, nil
}

// SafeClose is a helper function help to close the io
func safeClose(co io.Closer) {
	if cerr := co.Close(); cerr != nil {
		log.Error(cerr)
	}
}

func Contains[G []K, K comparable](slice G, ele K) bool {
	for _, item := range slice {
		if item == ele {
			return true
		}
	}
	return false
}

func FindIndexInSlice(key string, col []string) int {
	for i, n := range col {
		if n == key {
			return i
		}
	}
	return -1
}

func Cast[K any](val interface{}) (K, error) {
	var assertedValue K
	if IsInterfaceNil(val) {
		return assertedValue, ErrTypeCast(fmt.Errorf("nil interface cannot be type casted"))
	}
	var ok bool
	assertedValue, ok = val.(K)
	if !ok {
		return assertedValue, ErrTypeCast(fmt.Errorf("the underlying type of the interface is %s", reflect.TypeOf(val).Name()))
	}
	return assertedValue, nil
}

func MarshalAndUnmarshal[fromType any, toType any](val fromType) (unmarshalledvalue toType, err error) {
	data, err := Marshal(val)
	if err != nil {
		return
	}

	err = Unmarshal(data, &unmarshalledvalue)
	if err != nil {
		return
	}
	return
}

// IsClosed reports whether ch is closed and drained. It attempts one
// nonblocking receive. If a value is available, including from a waiting
// sender, IsClosed consumes it and returns false.
func IsClosed[K any](ch chan K) bool {
	select {
	case _, ok := <-ch:
		return !ok
	default:
		return false
	}
}

// WriteToFile writes the given content to the given file path
func WriteToFile(path string, content string) error {
	file, err := createWritableFile(path)
	if err != nil {
		return ErrCreateFile(err, path)
	}

	_, err = file.WriteString(content)
	if err != nil {
		if closeErr := file.Close(); closeErr != nil {
			return ErrWriteFile(errors.Join(err, closeErr), path)
		}
		return ErrWriteFile(err, path)
	}
	// Close the file to save the changes.
	err = file.Close()
	if err != nil {
		return ErrWriteFile(err, path)
	}
	return nil
}

// FormatName formats the given string to by replacing " " with "-"
func FormatName(input string) string {
	formatedName := strings.ReplaceAll(input, " ", "-")
	formatedName = strings.ToLower(formatedName)
	return formatedName
}

// Each lowercase ASCII letter must appear exactly once so sampling by index gives every letter equal probability.
const randomAlphabetCharset = "abcdefghijklmnopqrstuvwxyz"

func GetRandomAlphabetsOfDigit(length int) (s string) {
	charSet := randomAlphabetCharset
	for i := 0; i < length; i++ {
		random := mathrand.Intn(len(charSet))
		randomChar := charSet[random]
		s += string(randomChar)
	}
	return
}

// combineErrors merges a slice of error
// into one error separated by the given separator
func CombineErrors(errs []error, sep string) error {
	if len(errs) == 0 {
		return nil
	}

	var errString []string
	for _, err := range errs {
		errString = append(errString, err.Error())
	}

	return errors.New(strings.Join(errString, sep))
}

func MergeMaps(mergeInto, toMerge map[string]interface{}) map[string]interface{} {
	if mergeInto == nil {
		mergeInto = make(map[string]interface{})
	}
	for k, v := range toMerge {
		mergeInto[k] = v
	}
	return mergeInto
}

func WriteYamlToFile[K any](outputPath string, data K) (err error) {
	file, err := createWritableFile(outputPath)
	if err != nil {
		return ErrCreateFile(err, outputPath)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = ErrWriteFile(errors.Join(err, closeErr), outputPath)
		}
	}()

	defer func() {
		if recovered := recover(); recovered != nil {
			switch value := recovered.(type) {
			case error:
				err = ErrMarshal(value)
			default:
				err = ErrMarshal(fmt.Errorf("%v", value))
			}
		}
	}()

	if err := yamlwrite.Encode(file, data, 2); err != nil {
		return ErrMarshal(err)
	}

	return nil
}

func WriteJSONToFile[K any](outputPath string, data K) error {
	byt, err := jsonMarshalIndent(data, "", "  ")

	if err != nil {
		return ErrMarshal(err)
	}
	err = os.WriteFile(outputPath, byt, 0644)

	if err != nil {
		return ErrWriteFile(err, outputPath)
	}
	return nil
}

func CreateDirectory(path string) error {
	err := os.MkdirAll(path, 0755)
	if err != nil {
		err = ErrCreateDir(err, path)

		return err
	}
	return nil
}

func ReplaceSpacesAndConvertToLowercase(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, " ", ""))
}
func ReplaceSpacesWithHyphenAndConvertToLowercase(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, " ", "-"))
}
func ExtractDomainFromURL(location string) string {
	parsedURL, err := url.Parse(location)
	// If unable to extract domain return the location as is.
	if err != nil {
		return location
	}
	return regexp.MustCompile(`(([a-zA-Z0-9-]+\.)([a-zA-Z0-9-]+))$`).FindString(parsedURL.Hostname())
}

func IsInterfaceNil(val interface{}) bool {
	if val == nil {
		return true
	}
	return reflect.ValueOf(val).IsZero()
}

func IsSchemaEmpty(schema string) (valid bool) {
	if schema == "" {
		return
	}
	m := make(map[string]interface{})
	_ = json.Unmarshal([]byte(schema), &m)
	if m["properties"] == nil {
		return
	}
	valid = true
	return
}
func FindEntityType(content []byte) (entity.EntityType, error) {
	var tempMap map[string]interface{}
	if err := json.Unmarshal(content, &tempMap); err != nil {
		return "", ErrUnmarshal(err)
	}
	schemaVersion, err := Cast[string](tempMap["schemaVersion"])
	if err != nil {
		return "", ErrInvalidSchemaVersion
	}
	lastIndex := strings.LastIndex(schemaVersion, "/")
	if lastIndex != -1 {
		schemaVersion = schemaVersion[:lastIndex]
	}
	switch schemaVersion {
	case "relationships.meshery.io":
		return entity.RelationshipDefinition, nil
	case "components.meshery.io":
		return entity.ComponentDefinition, nil
	case "connections.meshery.io":
		return entity.ConnectionDefinition, nil
	case "models.meshery.io":
		return entity.Model, nil
	case "policies.meshery.io":
		return entity.PolicyDefinition, nil
	}
	return "", ErrInvalidSchemaVersion
}

// RecursiveCastMapStringInterfaceToMapStringInterface will convert a
// map[string]interface{} recursively => map[string]interface{}
func RecursiveCastMapStringInterfaceToMapStringInterface(in map[string]interface{}) map[string]interface{} {
	res := ConvertMapInterfaceMapString(in)
	out, _ := res.(map[string]interface{})

	return out
}

// ConvertMapInterfaceMapString converts map[interface{}]interface{} => map[string]interface{}
//
// It recurses into []interface{} and map[string]interface{} values, so nested
// maps are converted at any depth. Non-string keys are converted with fmt.Sprint.
func ConvertMapInterfaceMapString(v interface{}) interface{} {
	switch x := v.(type) {
	case map[interface{}]interface{}:
		m := map[string]interface{}{}
		for k, v2 := range x {
			switch k2 := k.(type) {
			case string:
				m[k2] = ConvertMapInterfaceMapString(v2)
			default:
				m[fmt.Sprint(k)] = ConvertMapInterfaceMapString(v2)
			}
		}
		v = m

	case []interface{}:
		for i, v2 := range x {
			x[i] = ConvertMapInterfaceMapString(v2)
		}

	case map[string]interface{}:
		for k, v2 := range x {
			x[k] = ConvertMapInterfaceMapString(v2)
		}
	}

	return v
}

// ConvertToJSONCompatible turns the maps yaml.Unmarshal produces into
// map[string]interface{}, at any depth, so the result can be passed to
// json.Marshal. Non-string keys such as 1 or true become "1" and "true".
// Keys that stringify to the same value, such as 1 and 1.0, collide: only one
// of them is kept, and which one is not defined, because Go map iteration order
// is random.
func ConvertToJSONCompatible(data interface{}) interface{} {
	return ConvertMapInterfaceMapString(data)
}
func YAMLToJSON(content []byte) ([]byte, error) {
	var jsonData interface{}
	if err := yaml.Unmarshal(content, &jsonData); err == nil {
		jsonData = ConvertToJSONCompatible(jsonData)
		convertedContent, err := jsonMarshal(jsonData)
		if err == nil {
			content = convertedContent
		} else {
			return nil, ErrUnmarshal(err)
		}
	} else {
		return nil, ErrUnmarshal(err)
	}
	return content, nil
}
func ExtractFile(filePath string, destDir string) error {
	if IsTarGz(filePath) {
		return ExtractTarGz(destDir, filePath)
	} else if IsZip(filePath) {
		return ExtractZip(destDir, filePath)
	}
	return ErrExtractType
}

// Convert path to svg Data
func ReadSVGData(baseDir, path string) (string, error) {
	fullPath := baseDir + path
	svgData, err := os.ReadFile(fullPath)
	if err != nil {
		return "", err
	}
	return string(svgData), nil
}
func Compress(src string, buf io.Writer) (err error) {
	zr := gzip.NewWriter(buf)
	tw := tar.NewWriter(zr)
	defer func() {
		if cerr := tw.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if cerr := zr.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	err = filepath.Walk(src, func(file string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			link, err = os.Readlink(file)
			if err != nil {
				return err
			}
		}

		header, err := tarHeaderForFile(fi, link)
		if err != nil {
			return err
		}

		relPath, err := relativePath(src, file)
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(relPath)

		if err := tw.WriteHeader(header); err != nil {
			return err
		}

		if fi.Mode().IsRegular() {
			data, err := os.Open(file)
			if err != nil {
				return err
			}

			_, err = copyToTarWriter(tw, data)
			_ = data.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// Check if a string is purely numeric
func isNumeric(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// Split version into components (numeric and non-numeric) using both '.' and '-'
func splitVersion(version string) []string {
	version = strings.ReplaceAll(version, "-", ".")
	return strings.Split(version, ".")
}

// versionInName matches a version embedded in a version directory, release tag
// or release asset name: an optional "v", two or more dot-separated numbers, an
// optional pre-release suffix such as "-rc1" or "-alpha.2" and optional build
// metadata such as "+f2ca803". Requiring a dot keeps digits in names such as
// "k6", "ec2" or "route53" from being read as versions.
var versionInName = regexp.MustCompile(`v?(\d+(?:\.\d+)+)(?:-([0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?`)

// singleNumberVersion matches a name that is a version with a single number,
// such as "v2" or "3-rc1". A single number is only a version when it is the
// whole name.
var singleNumberVersion = regexp.MustCompile(`^v?(\d+)(?:-([0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// versionAssetExtensions are file extensions a release asset name carries
// after its version. They are not part of the version.
var versionAssetExtensions = []string{".tar.gz", ".tgz", ".yaml", ".yml", ".json", ".zip"}

// versionChannelPrefixes are release-channel prefixes that are part of an
// upstream version name (linkerd publishes "edge-26.11.1"), so NormalizeVersion
// keeps them.
var versionChannelPrefixes = []string{"edge-", "stable-"}

// embeddedVersion is the version a name carries.
type embeddedVersion struct {
	prefix     string // text before the version, e.g. "release-"
	text       string // the version as written, e.g. "v1.7.6-rc1", including any build metadata
	release    []int  // numeric release segments, e.g. [1 7 6]
	prerelease string // pre-release suffix without its "-", e.g. "rc1"; empty for a release
}

// findEmbeddedVersion returns the last version embedded in name, ignoring a
// trailing release asset extension. A name that is a single-number version,
// such as "v2", carries that version.
func findEmbeddedVersion(name string) (embeddedVersion, bool) {
	for _, ext := range versionAssetExtensions {
		if strings.HasSuffix(name, ext) {
			name = strings.TrimSuffix(name, ext)
			break
		}
	}
	// A whole-name single-number version ("v2-rc1.2", "v2+build.4.5") must win
	// over a dotted number inside its suffix, which versionInName would match
	// instead. The anchored match only fires on a whole name, so prefixed and
	// multi-segment versions still fall through to versionInName.
	matches := singleNumberVersion.FindAllStringSubmatchIndex(name, -1)
	if len(matches) == 0 {
		matches = versionInName.FindAllStringSubmatchIndex(name, -1)
	}
	if len(matches) == 0 {
		return embeddedVersion{}, false
	}
	m := matches[len(matches)-1]
	v := embeddedVersion{prefix: name[:m[0]], text: name[m[0]:m[1]]}
	for _, segment := range strings.Split(name[m[2]:m[3]], ".") {
		n, err := strconv.Atoi(segment)
		if err != nil {
			return embeddedVersion{}, false
		}
		v.release = append(v.release, n)
	}
	if m[4] >= 0 {
		v.prerelease = name[m[4]:m[5]]
	}
	return v, true
}

// NormalizeVersion returns the version a release tag, chart name or release
// asset name carries, for use as a model version and its directory name:
// "release-v1.7.6-rc1" becomes "v1.7.6-rc1",
// "azureserviceoperator_customresourcedefinitions_v2.14.0.yaml" becomes
// "v2.14.0" and "ondat-operator-0.7.4.tgz" becomes "0.7.4". A release-channel
// prefix that is part of the upstream version name, such as linkerd's
// "edge-26.11.1", is kept, as is build metadata such as "0.3.4+f2ca803", and a
// name that carries no version is returned unchanged.
func NormalizeVersion(name string) string {
	v, ok := findEmbeddedVersion(name)
	if !ok {
		return name
	}
	for _, channel := range versionChannelPrefixes {
		if strings.HasSuffix(v.prefix, channel) {
			return channel + v.text
		}
	}
	return v.text
}

// compareEmbeddedVersions orders two embedded versions: numerically by release
// segments, then a release above its own pre-releases, then pre-releases in
// natural order, so "rc2" sorts below "rc10". As in semver, build metadata does
// not affect the order.
func compareEmbeddedVersions(a, b embeddedVersion) int {
	for i := 0; i < len(a.release) || i < len(b.release); i++ {
		var x, y int
		if i < len(a.release) {
			x = a.release[i]
		}
		if i < len(b.release) {
			y = b.release[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	switch {
	case a.prerelease == b.prerelease:
		return 0
	case a.prerelease == "":
		return 1
	case b.prerelease == "":
		return -1
	}
	return compareNatural(a.prerelease, b.prerelease)
}

// naturalChunk matches a run of digits or a run of non-digits.
var naturalChunk = regexp.MustCompile(`\d+|\D+`)

// compareNatural compares two strings chunk by chunk: numeric chunks by value,
// others lexically, with numeric chunks below non-numeric ones.
func compareNatural(a, b string) int {
	aChunks := naturalChunk.FindAllString(a, -1)
	bChunks := naturalChunk.FindAllString(b, -1)
	for i := 0; i < len(aChunks) && i < len(bChunks); i++ {
		aNum, aErr := strconv.Atoi(aChunks[i])
		bNum, bErr := strconv.Atoi(bChunks[i])
		switch {
		case aErr == nil && bErr == nil:
			if aNum != bNum {
				if aNum > bNum {
					return 1
				}
				return -1
			}
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		default:
			if c := strings.Compare(aChunks[i], bChunks[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(aChunks) > len(bChunks):
		return 1
	case len(aChunks) < len(bChunks):
		return -1
	}
	return 0
}

// compareVersions orders two version directory names. A name that carries an
// embedded version ranks above one that carries none, so the order stays
// consistent when both are mixed. Names that both carry a version are ordered
// by it, so a tag or file name prefix ("release-v1.7.6-rc1", "..._v2.14.0.yaml")
// no longer outranks a higher version; on a tie, the name that is exactly its
// version ranks above a decorated one. Names that carry no version keep the
// segment-wise ordering of compareVersionSegments.
func compareVersions(v1, v2 string) int {
	e1, ok1 := findEmbeddedVersion(v1)
	e2, ok2 := findEmbeddedVersion(v2)
	switch {
	case ok1 && !ok2:
		return 1
	case ok2 && !ok1:
		return -1
	case !ok1:
		return compareVersionSegments(v1, v2)
	}
	if c := compareEmbeddedVersions(e1, e2); c != 0 {
		return c
	}
	plain1 := strings.TrimPrefix(v1, "v") == strings.TrimPrefix(e1.text, "v")
	plain2 := strings.TrimPrefix(v2, "v") == strings.TrimPrefix(e2.text, "v")
	switch {
	case plain1 && !plain2:
		return 1
	case plain2 && !plain1:
		return -1
	}
	return compareVersionSegments(v1, v2)
}

// compareVersionSegments compares two version strings segment by segment,
// splitting on '.' and '-'.
func compareVersionSegments(v1, v2 string) int {
	v1Components := splitVersion(v1)
	v2Components := splitVersion(v2)

	maxLen := len(v1Components)
	if len(v2Components) > maxLen {
		maxLen = len(v2Components)
	}

	for i := 0; i < maxLen; i++ {
		var part1, part2 string
		if i < len(v1Components) {
			part1 = v1Components[i]
		}
		if i < len(v2Components) {
			part2 = v2Components[i]
		}

		if isNumeric(part1) && isNumeric(part2) {
			num1, _ := strconv.Atoi(part1)
			num2, _ := strconv.Atoi(part2)
			if num1 != num2 {
				return num1 - num2
			}
		} else if isNumeric(part1) && !isNumeric(part2) {
			return -1
		} else if !isNumeric(part1) && isNumeric(part2) {
			return 1
		} else {
			if part1 != part2 {
				return strings.Compare(part1, part2)
			}
		}
	}

	return 0
}

// Function to get all version directories sorted in descending order
func GetAllVersionDirsSortedDesc(modelVersionsDirPath string) ([]string, error) {
	type versionInfo struct {
		original string
		dirPath  string
	}
	entries, err := os.ReadDir(modelVersionsDirPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read versions directory '%s': %w", modelVersionsDirPath, err)
	}

	if len(entries) == 0 {
		return nil, fmt.Errorf("no version directories found in '%s'", modelVersionsDirPath)
	}

	versions := []versionInfo{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		versionDirPath := filepath.Join(modelVersionsDirPath, entry.Name())
		versionStr := entry.Name()

		// Optionally remove leading 'v'
		versionStr = strings.TrimPrefix(versionStr, "v")

		if versionStr == "" {
			continue
		}

		versions = append(versions, versionInfo{
			original: versionStr,
			dirPath:  versionDirPath,
		})
	}

	if len(versions) == 0 {
		return nil, fmt.Errorf("no valid version directories found in '%s'", modelVersionsDirPath)
	}

	sort.Slice(versions, func(i, j int) bool {
		return compareVersions(versions[i].original, versions[j].original) > 0
	})

	sortedDirPaths := make([]string, len(versions))
	for i, v := range versions {
		sortedDirPaths[i] = v.dirPath
	}

	return sortedDirPaths, nil
}

// isDirectoryNonEmpty checks if a directory exists and is non-empty
func IsDirectoryNonEmpty(dirPath string) bool {
	fi, err := os.Stat(dirPath)
	if err != nil {
		return false
	}
	if !fi.IsDir() {
		return false
	}

	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return false
	}

	return len(entries) > 0
}

// AsKubeStatusErr returns the first *kubeerror.StatusError matched by [errors.As].
// It returns (nil, false) if there is no match or the matched pointer is nil.
func AsKubeStatusErr(err error) (*kubeerror.StatusError, bool) {
	var statusErr *kubeerror.StatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		return statusErr, true
	}
	return nil, false
}

// IsErrKubeStatusErr reports whether [AsKubeStatusErr] succeeds.
// Use [AsKubeStatusErr] to retrieve the status error when err may wrap it.
func IsErrKubeStatusErr(err error) bool {
	_, ok := AsKubeStatusErr(err)
	return ok
}

// handleStatusReason processes the high-level reason for the error and generates appropriate messaging
func handleStatusReason(reason v1.StatusReason) (probableCause, remedy string) {
	switch reason {
	case v1.StatusReasonUnauthorized:
		return "User authentication failed or authentication credentials were not provided",
			"Ensure you have provided valid authentication credentials and they have not expired"

	case v1.StatusReasonForbidden:
		return "The server understood the request but refuses to authorize it",
			"Verify you have the necessary permissions to perform this operation"

	case v1.StatusReasonNotFound:
		return "The requested resource does not exist on the server",
			"Check if the resource name and namespace are correct, and the resource exists"

	case v1.StatusReasonAlreadyExists:
		return "The resource you are trying to create already exists",
			"Either use a different name for your resource or update the existing resource instead"

	case v1.StatusReasonConflict:
		return "The requested operation conflicts with an existing resource or operation",
			"Retrieve the latest state of the resource and retry your operation"

	case v1.StatusReasonGone:
		return "The requested resource is no longer available",
			"The resource has been deleted or moved. Update your configuration to reference existing resources"

	case v1.StatusReasonInvalid:
		return "The provided resource specification is invalid",
			"Review the resource specification and correct any validation errors"

	case v1.StatusReasonServerTimeout:
		return "The server timed out while processing the request",
			"The server is temporarily unable to handle the request. Try again later"

	case v1.StatusReasonTimeout:
		return "The operation could not be completed within the specified time",
			"Consider increasing timeout values or retry the operation"

	case v1.StatusReasonTooManyRequests:
		return "Too many requests are being sent to the server",
			"Reduce the rate of requests or wait before retrying"

	case v1.StatusReasonBadRequest:
		return "The request was invalid or cannot be served",
			"Review and correct the format of your request"

	case v1.StatusReasonMethodNotAllowed:
		return "The requested operation is not supported",
			"Verify that the operation is valid for this type of resource"

	case v1.StatusReasonInternalError:
		return "An internal error occurred while processing the request",
			"This is a server-side issue. Contact your cluster administrator if the problem persists"

	case v1.StatusReasonExpired:
		return "The requested resource has expired",
			"The resource needs to be recreated or refreshed"

	case v1.StatusReasonServiceUnavailable:
		return "The service is currently unavailable",
			"The server is temporarily unable to handle requests. Try again later"

	default:
		return "An unexpected error occurred while processing the request",
			"Review the error details and ensure your request is valid"
	}
}

// handleStatusCause processes specific validation errors and field-level issues
func handleStatusCause(cause v1.StatusCause, kind string) (probableCause, remedy string) {
	switch cause.Type {
	case v1.CauseTypeFieldValueNotFound:
		return fmt.Sprintf("The specified value for field '%s' was not found", cause.Field),
			fmt.Sprintf("Ensure the value referenced in field '%s' exists before creating this resource", cause.Field)

	case v1.CauseTypeFieldValueRequired:
		return fmt.Sprintf("Required field '%s' was not provided in the %s specification", cause.Field, kind),
			fmt.Sprintf("Add the required field '%s' to your %s manifest", cause.Field, kind)

	case v1.CauseTypeFieldValueDuplicate:
		return fmt.Sprintf("Duplicate value found for field '%s'", cause.Field),
			fmt.Sprintf("Ensure the value for field '%s' is unique", cause.Field)

	case v1.CauseTypeFieldValueInvalid:
		return fmt.Sprintf("Invalid value provided for field '%s': %s", cause.Field, cause.Message),
			fmt.Sprintf("Correct the value for field '%s' according to the validation requirements", cause.Field)

	case v1.CauseTypeUnexpectedServerResponse:
		return "The server returned an unexpected response",
			"This is likely a server-side issue. Contact your cluster administrator"

	default:
		return fmt.Sprintf("Issue with field '%s': %s", cause.Field, cause.Message),
			"Review and correct the specified field according to the error message."
	}
}

// ParseKubeStatusErr converts Kubernetes API errors into user-friendly messages
func ParseKubeStatusErr(err *kubeerror.StatusError) (shortDescription, longDescription, probableCause, remedy []string) {
	shortDescription = make([]string, 0)
	longDescription = make([]string, 0)
	probableCause = make([]string, 0)
	remedy = make([]string, 0)

	if err == nil {
		return
	}

	status := err.Status()

	// Add the high-level error message with status code to longDescription
	longDescription = append(longDescription, fmt.Sprintf("[Status Code: %d] %s", status.Code, status.Message))

	pc, rem := handleStatusReason(status.Reason)
	probableCause = append(probableCause, pc)
	remedy = append(remedy, rem)

	// Add specific field validation errors
	if status.Details != nil && len(status.Details.Causes) > 0 {
		for _, cause := range status.Details.Causes {
			longDescription = append(longDescription, fmt.Sprintf("Field '%s': %s", cause.Field, cause.Message))

			pc, rem := handleStatusCause(cause, status.Details.Kind)
			probableCause = append(probableCause, pc)
			remedy = append(remedy, rem)
		}
	} else {
		// If no specific causes are provided, add the general reason-based guidance
		pc, rem := handleStatusReason(status.Reason)
		probableCause = append(probableCause, pc)
		remedy = append(remedy, rem)
	}

	return
}

func TrackTime(logger logger.Handler, start time.Time, name string) {

	elapsed := time.Since(start)
	logger.Debugf("%s took %s\n", name, elapsed)
}

// TruncateErrorMessage truncates an error message to a specified word limit.
func TruncateErrorMessage(err error, wordLimit int) error {
	if err == nil {
		return nil
	}

	words := strings.Fields(err.Error())
	if len(words) > wordLimit {
		words = words[:wordLimit]
		return errors.New(strings.Join(words, " ") + "...")
	}

	return err
}

// SanitizePattern recursively trims leading and trailing whitespace from all
// string keys and string values within a map (such as a component's
// Configuration). Non-string types (bool, int, float64, nil, etc.) are
// passed through unchanged. Returns an error if trimming causes two distinct
// keys to collide (e.g. " name" and "name ").
func SanitizePattern(input map[string]interface{}) (map[string]interface{}, error) {
	if input == nil {
		return nil, nil
	}
	output := make(map[string]interface{}, len(input))
	for k, v := range input {
		trimmedKey := strings.TrimSpace(k)
		if _, exists := output[trimmedKey]; exists {
			return nil, fmt.Errorf("key collision after trimming whitespace: %q", trimmedKey)
		}
		sanitizedValue, err := sanitizeValue(v)
		if err != nil {
			return nil, err
		}
		output[trimmedKey] = sanitizedValue
	}
	return output, nil
}

// sanitizeValue trims strings, recurses into maps and slices, and leaves
// every other type untouched. Nil slices are preserved as nil rather than
// converted to empty slices.
func sanitizeValue(v interface{}) (interface{}, error) {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val), nil
	case map[string]interface{}:
		return SanitizePattern(val)
	case []interface{}:
		if val == nil {
			return val, nil
		}
		out := make([]interface{}, len(val))
		for i, item := range val {
			sanitizedItem, err := sanitizeValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = sanitizedItem
		}
		return out, nil
	default:
		return v, nil
	}
}
