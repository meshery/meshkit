package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/meshery/meshkit/utils"
	"github.com/meshery/schemas/models/v1beta3/component"
	"gopkg.in/yaml.v3"
)

const maxHashedPathAttempts = 1000

type componentIdentityEnvelope struct {
	Component component.Component `json:"component" yaml:"component"`
}

type malformedComponentError struct {
	path string
	err  error
}

func (e *malformedComponentError) Error() string {
	return fmt.Sprintf("unmarshal existing component %s: %v", e.path, e.err)
}

func (e *malformedComponentError) Unwrap() error {
	return e.err
}

// writeComponentDefinition writes comp under componentDirPath without dropping
// components that share a Kind across distinct API groups.
//
// The first component for a Kind is written as "<Kind>.<fileType>". Additional
// components with the same Kind and a different API group are written as
// "<Kind>.<group>.<fileType>" (falling back to a short group hash suffix on
// sanitized filename collisions). If a component with matching Kind and API
// group already exists in componentDirPath, writing is skipped and
// alreadyExists is reported as true.
func writeComponentDefinition(comp component.ComponentDefinition, componentDirPath, fileType string) (bool, error) {
	if comp.Component.Kind == "" {
		return false, nil
	}
	if fileType == "" {
		fileType = "json"
	}

	safeKind := sanitizeFileToken(comp.Component.Kind, "component")
	group := componentAPIGroup(comp.Component.Version)

	exists, err := componentGroupExists(componentDirPath, safeKind, comp.Component.Kind, group, fileType)
	if err != nil {
		return false, err
	}
	if exists {
		return true, nil
	}

	targetPath, err := resolveComponentOutputPath(componentDirPath, safeKind, group, fileType)
	if err != nil {
		return false, err
	}

	if fileType == "yaml" {
		return false, utils.WriteYamlToFile[component.ComponentDefinition](targetPath, comp)
	}
	return false, utils.WriteJSONToFile[component.ComponentDefinition](targetPath, comp)
}

func componentAPIGroup(apiVersion string) string {
	apiVersion = strings.TrimSpace(apiVersion)
	if group, _, ok := strings.Cut(apiVersion, "/"); ok {
		return group
	}
	return ""
}

func componentGroupExists(componentDirPath, safeKind, kind, group, fileType string) (bool, error) {
	entries, err := os.ReadDir(componentDirPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}

	extSuffix := "." + fileType

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !matchesKindCandidateFile(name, safeKind, kind, extSuffix) {
			continue
		}

		existing, readErr := readComponentIdentity(filepath.Join(componentDirPath, name), fileType)
		if readErr != nil {
			var malformed *malformedComponentError
			if errors.As(readErr, &malformed) {
				if Log != nil {
					Log.Error(readErr)
				}
				continue
			}
			return false, readErr
		}
		if existing.Kind == kind && componentAPIGroup(existing.Version) == group {
			return true, nil
		}
	}

	return false, nil
}

func matchesKindCandidateFile(name, safeKind, kind, extSuffix string) bool {
	if !strings.HasSuffix(name, extSuffix) {
		return false
	}
	if name == safeKind+extSuffix || strings.HasPrefix(name, safeKind+".") {
		return true
	}
	if kind != "" && kind != safeKind {
		return name == kind+extSuffix || strings.HasPrefix(name, kind+".")
	}
	return false
}

func readComponentIdentity(path, fileType string) (component.Component, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return component.Component{}, err
	}

	var envelope componentIdentityEnvelope
	if fileType == "yaml" {
		if err := yaml.Unmarshal(data, &envelope); err != nil {
			return component.Component{}, &malformedComponentError{path: path, err: err}
		}
		return envelope.Component, nil
	}

	if err := json.Unmarshal(data, &envelope); err != nil {
		return component.Component{}, &malformedComponentError{path: path, err: err}
	}
	return envelope.Component, nil
}

func resolveComponentOutputPath(componentDirPath, safeKind, group, fileType string) (string, error) {
	defaultPath, err := safePathInDir(componentDirPath, safeKind+"."+fileType)
	if err != nil {
		return "", err
	}
	occupied, err := fileExists(defaultPath)
	if err != nil {
		return "", err
	}
	if !occupied {
		return defaultPath, nil
	}

	groupToken := sanitizeFileToken(group, "core")
	groupPath, err := safePathInDir(componentDirPath, fmt.Sprintf("%s.%s.%s", safeKind, groupToken, fileType))
	if err != nil {
		return "", err
	}
	occupied, err = fileExists(groupPath)
	if err != nil {
		return "", err
	}
	if !occupied {
		return groupPath, nil
	}

	sum := sha256.Sum256([]byte(group))
	hashPrefix := hex.EncodeToString(sum[:4])
	baseHashedName := fmt.Sprintf("%s.%s.%s.%s", safeKind, groupToken, hashPrefix, fileType)
	for attempt := 0; attempt < maxHashedPathAttempts; attempt++ {
		candidateName := baseHashedName
		if attempt > 0 {
			candidateName = fmt.Sprintf("%s.%s.%s-%d.%s", safeKind, groupToken, hashPrefix, attempt+1, fileType)
		}
		candidatePath, err := safePathInDir(componentDirPath, candidateName)
		if err != nil {
			return "", err
		}
		occupied, err = fileExists(candidatePath)
		if err != nil {
			return "", err
		}
		if !occupied {
			return candidatePath, nil
		}
	}

	return "", fmt.Errorf("unable to find unoccupied output path for kind %q and group %q in %q", safeKind, group, componentDirPath)
}

func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func safePathInDir(dir, filename string) (string, error) {
	cleanDir := filepath.Clean(dir)
	target := filepath.Join(cleanDir, filename)
	rel, err := filepath.Rel(cleanDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("component output path %q escapes directory %q", target, cleanDir)
	}
	return target, nil
}

func sanitizeFileToken(raw, fallback string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	cleaned := strings.Trim(b.String(), ".-")
	if cleaned == "" {
		return fallback
	}
	return cleaned
}
