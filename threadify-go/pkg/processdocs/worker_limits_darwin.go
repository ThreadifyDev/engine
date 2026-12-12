//go:build darwin

package processdocs

import "golang.org/x/sys/unix"

func limitWorkerResources() error {
	// Darwin does not implement a usable RLIMIT_DATA/RLIMIT_AS for Go's heap.
	// The worker has a heap budget and allocation watchdog, and the parent can
	// kill it at the hard wall-time deadline. CPU time is limited by the OS.
	return unix.Setrlimit(unix.RLIMIT_CPU, &unix.Rlimit{Cur: 6, Max: 7})
}
