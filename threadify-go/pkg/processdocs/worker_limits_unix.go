//go:build linux

package processdocs

import "golang.org/x/sys/unix"

func limitWorkerResources() error {
	// RLIMIT_DATA bounds heap/data allocations without constraining the large
	// virtual address space reserved by Go's allocator. The parent also enforces
	// wall time, even if the parser is stuck in a non-I/O loop.
	if err := unix.Setrlimit(unix.RLIMIT_DATA, &unix.Rlimit{Cur: 256 << 20, Max: 256 << 20}); err != nil {
		return err
	}
	return unix.Setrlimit(unix.RLIMIT_CPU, &unix.Rlimit{Cur: 6, Max: 7})
}
