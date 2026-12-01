// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package job

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ParseBytes parses a byte count, optionally with a K, M, G or T suffix
// (powers of 1024, either case).
func ParseBytes(s string) (int64, error) {
	num, shift := s, 0
	if s != "" {
		if i := strings.IndexByte("KMGT", byte(strings.ToUpper(s[len(s)-1:])[0])); i >= 0 {
			num, shift = s[:len(s)-1], 10*(i+1)
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64>>shift {
		return 0, fmt.Errorf("%q is not a positive byte count such as 4G, 512M or 1000000", s)
	}
	return n << shift, nil
}
