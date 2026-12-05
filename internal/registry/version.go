package registry

import (
	"strconv"
	"strings"
)

// VersionLess reports whether version a is older than b, comparing the
// numeric parts in order ("2.9.0" < "2.10.0"). Two versions that cannot be
// compared as numbers are older than each other whenever they differ, so
// that a change of scheme is never mistaken for "up to date".
func VersionLess(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	if len(pa) == 0 || len(pb) == 0 {
		return a != b
	}
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return len(pa) < len(pb)
}

func versionParts(v string) []int {
	var parts []int
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' }) {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil
		}
		parts = append(parts, n)
	}
	return parts
}
