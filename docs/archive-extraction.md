# Archive extraction in utils

The ZIP and gzip-compressed TAR readers write entries through a shared destination
in `internal/archive`. The destination creates directories and writes regular
files through a single Go `os.Root` for each extraction. Each file is closed
before the reader advances. The destination validates and cleans entry paths
before use. Directory entries that normalize to `.` denote the root. ZIP
entries keep their recorded permission bits; if a ZIP entry records zero
permission bits, newly extracted directories use `0755` and regular files use
`0644`. TAR entry modes are not applied: TAR directories are created with
`0755` and regular files with `0666`. All modes are subject to the process
umask.

The TAR reader ignores global PAX metadata. Go applies per-file PAX metadata
to the following entry, including its long filename. TAR entries other than
regular files, directories and global PAX metadata are rejected.

Every ZIP entry that is not a directory is written as a regular file holding the
entry data, whatever its recorded mode. A symlink entry therefore becomes a
regular file containing the link target text; no filesystem link is created.

The `files` package still has its own readers for sanitization and design import.
