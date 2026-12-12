//go:build !linux && !darwin && !windows

package processdocs

import "errors"

func limitWorkerResources() error {
	return errors.New("PDF worker resource limits are unavailable on this platform")
}
