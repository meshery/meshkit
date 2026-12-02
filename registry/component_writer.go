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

type componentIdentityEnvelope struct {
	Component component.Component `json:"component" yaml:"component"`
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

	exactName := safeKind + "." + fileType
	groupPrefix := safeKind + "."
	extSuffix := "." + fileType

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name != exactName && !(strings.HasPrefix(name, groupPrefix) && strings.HasSuffix(name, extSuffix)) {
			continue
		}

		existing, readErr := readComponentIdentity(filepath.Join(componentDirPath, name), fileType)
		if readErr != nil {
			return false, readErr
		}
		if existing.Kind == kind && componentAPIGroup(existing.Version) == group {
			return true, nil
		}
	}

	return false, nil
}

func readComponentIdentity(path, fileType string) (component.Component, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return component.Component{}, err
	}

	var envelope componentIdentityEnvelope
	if fileType == "yaml" {
		if err := yaml.Unmarshal(data, &envelope); err != nil {
			return component.Component{}, fmt.Errorf("unmarshal existing component %s: %w", path, err)
		}
		return envelope.Component, nil
	}

	if err := json.Unmarshal(data, &envelope); err != nil {
		return component.Component{}, fmt.Errorf("unmarshal existing component %s: %w", path, err)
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
	hashedName := fmt.Sprintf("%s.%s.%s.%s", safeKind, groupToken, hex.EncodeToString(sum[:4]), fileType)
	return safePathInDir(componentDirPath, hashedName)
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
