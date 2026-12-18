# Archive extraction in utils

The ZIP and gzip-compressed TAR readers write entries through a shared destination
in `internal/archive`. The destination creates directories and writes regular
files through a single Go `os.Root` for each extraction. Each file is closed
before the reader advances. Directory entries named `.` or `./` denote the root.

The TAR reader ignores global PAX metadata. Go applies per-file PAX metadata
to the following entry, including its long filename. TAR entries other than
regular files, directories and global PAX metadata are rejected.

Every ZIP entry that is not a directory is written as a regular file holding the
entry data, whatever its recorded mode. A symlink entry therefore becomes a
regular file containing the link target text; no filesystem link is created.

The `files` package still has its own readers for sanitization and design import.
