package registration

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var UISVGPaths = make([]string, 1)

func WriteAndReplaceSVGWithFileSystemPath(svgColor, svgWhite, svgComplete string, baseDir, dirname, filename string, isModel bool) (svgColorPath, svgWhitePath, svgCompletePath string) {
	filename = strings.ToLower(filename)
	// dirname and filename come from model and component names, which an
	// imported archive controls. Each must be a single path segment, and every
	// directory and file written below must stay inside baseDir, so a name such
	// as ../../elsewhere cannot place SVG files outside the SVG directory.
	if !isSinglePathSegment(dirname) || !isSinglePathSegment(filename) {
		fmt.Printf("skipping SVG write: %q and %q must each be a single path segment\n", dirname, filename)
		return
	}
	successCreatingDirectory := false
	defer func() {
		if successCreatingDirectory {
			UISVGPaths = append(UISVGPaths, filepath.Join(baseDir, dirname))
		}
	}()
	if svgColor != "" {
		path := filepath.Join(baseDir, dirname, "color")
		filePath := filepath.Join(path, filename+"-color.svg")
		if err := checkWithinBaseDir(baseDir, filePath); err != nil {
			fmt.Printf("skipping SVG write to %q: %v\n", filePath, err)
			return
		}
		err := os.MkdirAll(path, 0777)
		if err != nil {
			fmt.Println(err)
			return
		}
		successCreatingDirectory = true

		f, err := os.Create(filePath)
		if err != nil {
			fmt.Println(err)
			return
		}
		_, err = f.WriteString(svgColor)
		if err != nil {
			fmt.Println(err)
			return
		}
		svgColorPath = getRelativePathForAPI(baseDir, filepath.Join(dirname, "color", filename+"-color.svg")) //Replace the actual SVG with path to SVG

	}
	if svgWhite != "" {
		path := filepath.Join(baseDir, dirname, "white")
		filePath := filepath.Join(path, filename+"-white.svg")
		if err := checkWithinBaseDir(baseDir, filePath); err != nil {
			fmt.Printf("skipping SVG write to %q: %v\n", filePath, err)
			return
		}
		err := os.MkdirAll(path, 0777)
		if err != nil {
			fmt.Println(err)
			return
		}
		successCreatingDirectory = true

		f, err := os.Create(filePath)
		if err != nil {
			fmt.Println(err)
			return
		}
		_, err = f.WriteString(svgWhite)
		if err != nil {
			fmt.Println(err)
			return
		}
		svgWhitePath = getRelativePathForAPI(baseDir, filepath.Join(dirname, "white", filename+"-white.svg")) //Replace the actual SVG with path to SVG

	}
	if svgComplete != "" {
		path := filepath.Join(baseDir, dirname, "complete")
		filePath := filepath.Join(path, filename+"-complete.svg")
		if err := checkWithinBaseDir(baseDir, filePath); err != nil {
			fmt.Printf("skipping SVG write to %q: %v\n", filePath, err)
			return
		}
		err := os.MkdirAll(path, 0777)
		if err != nil {
			fmt.Println(err)
			return
		}
		successCreatingDirectory = true

		f, err := os.Create(filePath)
		if err != nil {
			fmt.Println(err)
			return
		}
		_, err = f.WriteString(svgComplete)
		if err != nil {
			fmt.Println(err)
			return
		}
		svgCompletePath = getRelativePathForAPI(baseDir, filepath.Join(dirname, "complete", filename+"-complete.svg")) //Replace the actual SVG with path to SVG

	}
	return
}

func getRelativePathForAPI(baseDir, path string) string {
	ui := strings.TrimPrefix(baseDir, "../../")
	return filepath.Join(ui, path)
}

// isSinglePathSegment reports whether name is one non-empty path element that
// stays in the directory it is joined to. It rejects empty names, "." and
// "..", path separators of either platform, volume names and NUL bytes.
func isSinglePathSegment(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\\`) || strings.ContainsRune(name, 0) {
		return false
	}
	if filepath.VolumeName(name) != "" || filepath.IsAbs(name) {
		return false
	}
	return filepath.Base(name) == name
}

// checkWithinBaseDir returns an error unless target resolves inside baseDir.
// Both paths are cleaned and made absolute, and symbolic links are resolved on
// the deepest existing ancestor, so a link inside baseDir that points elsewhere
// is caught.
func checkWithinBaseDir(baseDir, target string) error {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	realBase, err := resolveExistingPrefix(absBase)
	if err != nil {
		return err
	}
	realTarget, err := resolveExistingPrefix(absTarget)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(realBase, realTarget)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("path resolves outside the SVG directory %q", baseDir)
	}
	return nil
}

// resolveExistingPrefix resolves symbolic links in the deepest ancestor of
// path that exists and appends the part that does not exist yet. It fails when
// something exists on the path but cannot be resolved, such as a dangling link.
func resolveExistingPrefix(path string) (string, error) {
	rest := ""
	cur := path
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if _, statErr := os.Lstat(cur); statErr == nil {
			return "", err
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return "", statErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return path, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}
