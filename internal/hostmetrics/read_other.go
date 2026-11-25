//go:build !linux

package hostmetrics

import "errors"

// Read is only implemented on Linux.
func Read(Paths) (Sample, error) {
	return Sample{}, errors.ErrUnsupported
}
