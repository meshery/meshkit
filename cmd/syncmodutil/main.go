package main

import (
	"fmt"
	"log"
	"os"

	"github.com/meshery/meshkit/cmd/syncmodutil/internal/modsync"
)

const defaultGoModPerm os.FileMode = 0o644

func main() {
	if len(os.Args) < 3 {
		log.Fatal("modsync <src> <dest>")
	}
	src := os.Args[1]
	dest := os.Args[2]
	var throwerr bool
	if len(os.Args) > 3 && os.Args[3] == "--err" {
		throwerr = true
	}

	g, err := run(src, dest, throwerr)
	if err != nil {
		log.Fatal(err)
	}
	g.PrintReplacedVersions()
}

func run(src, dest string, throwerr bool) (*modsync.GoMod, error) {
	g, err := loadSourceGoMod(src)
	if err != nil {
		return nil, err
	}

	newgomod, perm, err := computeSyncedGoMod(g, dest, throwerr)
	if err != nil {
		return nil, err
	}

	if err := os.WriteFile(dest, []byte(newgomod), perm); err != nil {
		return nil, err
	}
	return g, nil
}

func loadSourceGoMod(src string) (*modsync.GoMod, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	g, syncErr := modsync.New(f)
	closeErr := f.Close()
	if syncErr != nil {
		return nil, syncErr
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close %s: %w", src, closeErr)
	}
	return g, nil
}

func computeSyncedGoMod(g *modsync.GoMod, dest string, throwerr bool) (string, os.FileMode, error) {
	f, err := os.Open(dest)
	if err != nil {
		return "", 0, err
	}

	perm := defaultGoModPerm
	if info, statErr := f.Stat(); statErr == nil && info.Mode().Perm() != 0 {
		perm = info.Mode().Perm()
	}

	newgomod, syncErr := g.SyncRequire(f, throwerr)
	closeErr := f.Close()
	if syncErr != nil {
		return "", 0, syncErr
	}
	if closeErr != nil {
		return "", 0, fmt.Errorf("close %s: %w", dest, closeErr)
	}
	return newgomod, perm, nil
}
