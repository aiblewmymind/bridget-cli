// Package verifyver compares release versions without importing the Sigstore verifier.
package verifyver

import (
	"regexp"
	"strconv"
)

var semver = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// Newer reports a > b (x.y.z prefixes; a dev build "0.0.0-dev" is older than any release).
func Newer(a, b string) bool {
	pa, pb := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	if pa == nil {
		return false
	}
	if pb == nil {
		return true
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}
