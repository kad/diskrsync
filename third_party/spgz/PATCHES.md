Copy of github.com/dop251/spgz v1.2.1 (library only) with one fix in `flushWriteQueue`, in compression.go:
a retry after a failed write left zeros in place of blocks that had already been stored.
Drop this directory and the `replace` directive in ../../go.mod once a release upstream has the fix.
