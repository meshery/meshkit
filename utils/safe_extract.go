package utils

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ExtractLimits bounds the work an archive extraction may do, so that a small
// archive cannot expand into an unbounded amount of data or files.
//
// A zero field selects the corresponding default. A negative field disables
// that particular limit.
type ExtractLimits struct {
	// MaxFileSize is the largest number of bytes a single extracted file may contain.
	MaxFileSize int64
	// MaxTotalSize is the largest total number of bytes all extracted files may contain.
	MaxTotalSize int64
	// MaxEntries is the largest number of archive entries that may be processed.
	MaxEntries int
}

// Default extraction limits.
const (
	DefaultMaxExtractFileSize  int64 = 512 << 20 // 512 MiB
	DefaultMaxExtractTotalSize int64 = 2 << 30   // 2 GiB
	DefaultMaxExtractEntries         = 100_000
)

// DefaultExtractLimits returns the limits used by ExtractZip, ExtractTarGz,
// ExtractFile and the other extractors when the caller does not supply its own.
func DefaultExtractLimits() ExtractLimits {
	return ExtractLimits{
		MaxFileSize:  DefaultMaxExtractFileSize,
		MaxTotalSize: DefaultMaxExtractTotalSize,
		MaxEntries:   DefaultMaxExtractEntries,
	}
}

func (l ExtractLimits) withDefaults() ExtractLimits {
	if l.MaxFileSize == 0 {
		l.MaxFileSize = DefaultMaxExtractFileSize
	}
	if l.MaxTotalSize == 0 {
		l.MaxTotalSize = DefaultMaxExtractTotalSize
	}
	if l.MaxEntries == 0 {
		l.MaxEntries = DefaultMaxExtractEntries
	}
	return l
}

// SafeJoin joins an archive entry name onto destDir and returns the path the
// entry would be written to. It returns an error unless the entry name is a
// relative path that stays inside filepath.Clean(destDir).
//
// It rejects empty names, absolute paths (including names rooted with "/" or
// "\"), Windows drive-letter paths and UNC paths, and any ".." component,
// whether separated by "/" or by "\". As a final check it requires that
// filepath.Rel from the cleaned destination to the result neither is ".." nor
// starts with ".."+separator, and is not absolute.
func SafeJoin(destDir, entryName string) (string, error) {
	if entryName == "" {
		return "", ErrUnsafeArchivePath(entryName, "entry name is empty")
	}
	if strings.ContainsRune(entryName, 0) {
		return "", ErrUnsafeArchivePath(entryName, "entry name contains a NUL byte")
	}
	// Treat backslashes as separators so that "..\" tricks are caught on
	// every platform, not only on Windows.
	slashed := strings.ReplaceAll(entryName, "\\", "/")
	if strings.HasPrefix(slashed, "//") {
		return "", ErrUnsafeArchivePath(entryName, "UNC paths are not allowed")
	}
	if len(slashed) >= 2 && isASCIILetter(slashed[0]) && slashed[1] == ':' {
		return "", ErrUnsafeArchivePath(entryName, "Windows drive-letter paths are not allowed")
	}
	if strings.HasPrefix(slashed, "/") || filepath.IsAbs(entryName) || path.IsAbs(slashed) {
		return "", ErrUnsafeArchivePath(entryName, "absolute paths are not allowed")
	}
	for _, part := range strings.Split(slashed, "/") {
		if part == ".." {
			return "", ErrUnsafeArchivePath(entryName, "entry name contains a '..' component")
		}
	}
	cleaned := path.Clean(slashed)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || path.IsAbs(cleaned) {
		return "", ErrUnsafeArchivePath(entryName, "entry name escapes the destination")
	}

	dest := filepath.Clean(destDir)
	target := filepath.Join(dest, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(dest, target)
	if err != nil {
		return "", ErrUnsafeArchivePath(entryName, fmt.Sprintf("cannot relate entry to destination: %v", err))
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", ErrUnsafeArchivePath(entryName, "entry resolves outside the destination")
	}
	return target, nil
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// archiveExtractor writes archive entries beneath one destination directory.
type archiveExtractor struct {
	dest      string
	root      *os.Root
	limits    ExtractLimits
	skipLinks bool
	entries   int
	total     int64
}

func newArchiveExtractor(dest string, limits ExtractLimits, skipLinks bool) (*archiveExtractor, error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return nil, err
	}
	return &archiveExtractor{
		dest:      filepath.Clean(dest),
		root:      root,
		limits:    limits.withDefaults(),
		skipLinks: skipLinks,
	}, nil
}

func (e *archiveExtractor) close() {
	_ = e.root.Close()
}

func (e *archiveExtractor) countEntry(name string) error {
	e.entries++
	if e.limits.MaxEntries >= 0 && e.entries > e.limits.MaxEntries {
		return ErrArchiveLimitExceeded(name, fmt.Sprintf("archive has more than %d entries", e.limits.MaxEntries))
	}
	return nil
}

// relPath validates name with SafeJoin and returns its path relative to dest.
func (e *archiveExtractor) relPath(name string) (string, error) {
	target, err := SafeJoin(e.dest, name)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(e.dest, target)
	if err != nil {
		return "", ErrUnsafeArchivePath(name, err.Error())
	}
	return rel, nil
}

// checkNoSymlinkParents walks each existing component of rel below dest and
// fails if any of them is a symbolic link or is not a directory. The final
// component is included when includeLast is true.
func (e *archiveExtractor) checkNoSymlinkParents(name, rel string, includeLast bool) error {
	if rel == "." {
		return nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if !includeLast {
		parts = parts[:len(parts)-1]
	}
	cur := ""
	for _, part := range parts {
		if cur == "" {
			cur = part
		} else {
			cur = filepath.Join(cur, part)
		}
		info, err := e.root.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrUnsafeArchiveEntry(name, "path passes through a symbolic link in the destination")
		}
		if !info.IsDir() {
			return ErrUnsafeArchiveEntry(name, fmt.Sprintf("%q in the destination is not a directory", cur))
		}
	}
	return nil
}

// mkdirAll creates rel and its parents, refusing to descend through symlinks.
func (e *archiveExtractor) mkdirAll(name, rel string, perm os.FileMode) error {
	if err := e.checkNoSymlinkParents(name, rel, true); err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	return e.root.MkdirAll(rel, perm)
}

func clampMode(mode os.FileMode, fallback os.FileMode) os.FileMode {
	perm := mode.Perm() & 0o777
	if perm == 0 {
		return fallback
	}
	return perm
}

func (e *archiveExtractor) writeDir(name string, mode os.FileMode) error {
	rel, err := e.relPath(name)
	if err != nil {
		return err
	}
	return e.mkdirAll(name, rel, clampMode(mode, 0o755)|0o700)
}

// writeFile writes a regular file entry. src supplies the file contents.
func (e *archiveExtractor) writeFile(name string, mode os.FileMode, src io.Reader, copyFn func(dst io.Writer, src io.Reader, buf []byte) (int64, error)) error {
	rel, err := e.relPath(name)
	if err != nil {
		return err
	}
	if rel == "." {
		return ErrUnsafeArchivePath(name, "entry name refers to the destination directory itself")
	}
	if err := e.mkdirAll(name, filepath.Dir(rel), 0o755); err != nil {
		return err
	}
	if info, err := e.root.Lstat(rel); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrUnsafeArchiveEntry(name, "destination path is a symbolic link")
		}
		if !info.Mode().IsRegular() {
			return ErrUnsafeArchiveEntry(name, "destination path exists and is not a regular file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	perm := clampMode(mode, 0o644)
	// O_NOFOLLOW is not portable through os.Root on every platform, so the
	// Lstat check above is paired with removing any existing regular file and
	// creating the new one with O_EXCL, which fails if a symlink appears.
	if err := e.root.Remove(rel); err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := e.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	limited := &limitReader{r: src, limit: e.limits.MaxFileSize, totalLimit: e.limits.MaxTotalSize, total: &e.total, name: name}
	_, copyErr := copyFn(out, limited, nil)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// limitReader counts bytes read and fails once a per-file or total limit is passed.
type limitReader struct {
	r          io.Reader
	limit      int64
	totalLimit int64
	total      *int64
	name       string
	read       int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	// Offer at most one byte past the tightest remaining limit, so the byte
	// that crosses a limit is detected without writing a whole buffer past it.
	maxLen := int64(len(p))
	if l.limit >= 0 {
		maxLen = min(maxLen, l.limit-l.read+1)
	}
	if l.totalLimit >= 0 {
		maxLen = min(maxLen, l.totalLimit-*l.total+1)
	}
	if maxLen <= 0 {
		maxLen = 1
	}
	if maxLen < int64(len(p)) {
		p = p[:maxLen]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)
	*l.total += int64(n)
	if l.limit >= 0 && l.read > l.limit {
		return n, ErrArchiveLimitExceeded(l.name, fmt.Sprintf("file exceeds the per-file extraction limit of %d bytes", l.limit))
	}
	if l.totalLimit >= 0 && *l.total > l.totalLimit {
		return n, ErrArchiveLimitExceeded(l.name, fmt.Sprintf("archive exceeds the total extraction limit of %d bytes", l.totalLimit))
	}
	return n, err
}
