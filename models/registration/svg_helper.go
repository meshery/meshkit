package registration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/meshery/meshkit/utils"
)

var UISVGPaths = make([]string, 1)

func WriteAndReplaceSVGWithFileSystemPath(svgColor, svgWhite, svgComplete string, baseDir, dirname, filename string, isModel bool) (svgColorPath, svgWhitePath, svgCompletePath string) {
	filename = strings.ToLower(filename)
	if !utils.IsSafePathComponent(dirname) || !utils.IsSafePathComponent(filename) {
		fmt.Printf("unsafe SVG path component: dirname=%q filename=%q\n", dirname, filename)
		return
	}
	modelDir, err := utils.SafeJoinComponents(baseDir, dirname)
	if err != nil {
		fmt.Println(err)
		return
	}

	successCreatingDirectory := false
	defer func() {
		if successCreatingDirectory {
			UISVGPaths = append(UISVGPaths, modelDir)
		}
	}()

	if svgColor != "" {
		svgColorPath, err = writeSVGVariant(baseDir, dirname, filename, "color", svgColor)
		if err != nil {
			fmt.Println(err)
			return
		}
		successCreatingDirectory = true
	}
	if svgWhite != "" {
		svgWhitePath, err = writeSVGVariant(baseDir, dirname, filename, "white", svgWhite)
		if err != nil {
			fmt.Println(err)
			return
		}
		successCreatingDirectory = true
	}
	if svgComplete != "" {
		svgCompletePath, err = writeSVGVariant(baseDir, dirname, filename, "complete", svgComplete)
		if err != nil {
			fmt.Println(err)
			return
		}
		successCreatingDirectory = true
	}
	return
}

func writeSVGVariant(baseDir, dirname, filename, variant, svgContent string) (string, error) {
	dirPath, err := utils.SafeJoinComponents(baseDir, dirname, variant)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dirPath, 0777); err != nil {
		return "", err
	}

	filePath, err := utils.SafeJoinComponents(dirPath, filename+"-"+variant+".svg")
	if err != nil {
		return "", err
	}
	f, err := os.Create(filePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	if _, err := f.WriteString(svgContent); err != nil {
		return "", err
	}
	return getRelativePathForAPI(baseDir, filepath.Join(dirname, variant, filename+"-"+variant+".svg")), nil
}

func getRelativePathForAPI(baseDir, path string) string {
	ui := strings.TrimPrefix(baseDir, "../../")
	return filepath.Join(ui, path)
}
