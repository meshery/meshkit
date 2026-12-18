# Archive extraction in utils

The ZIP and gzip-compressed TAR readers write entries through a shared destination
in `internal/archive`. The destination creates directories and writes regular
files through a single Go `os.Root` for each extraction. Each file is closed
before the reader advances. Directory entries named `.` or `./` denote the root.

The TAR reader ignores global PAX metadata. Go applies per-file PAX metadata
to the following entry, including its long filename. ZIP entries with special
file modes and TAR entries other than regular files, directories and global
PAX metadata are rejected.

The `files` package still has its own readers for sanitization and design import.
