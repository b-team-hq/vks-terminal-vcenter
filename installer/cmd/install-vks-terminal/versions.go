// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"strconv"
	"strings"
)

// older is whether version a comes before version b, by semantic versioning (1.2.3-rc.1 < 1.2.3).
func older(a, b string) bool { return compareVersions(a, b) < 0 }

// compareVersions orders two versions: negative if a comes first, positive if b does. What is not
// a number where one belongs counts as 0, and build metadata (+...) does not count.
func compareVersions(a, b string) int {
	type identifier struct {
		text    bool // a pre-release identifier that is not a number: after every number
		number  float64
		written string
	}
	key := func(v string) (numbers []float64, pre []identifier, released bool) {
		v, _, _ = strings.Cut(v, "+")
		core, rest, isPre := strings.Cut(v, "-")
		if core != "" {
			for _, part := range strings.Split(core, ".") {
				n, _ := strconv.ParseFloat(part, 64)
				numbers = append(numbers, n)
			}
		}
		if !isPre {
			return numbers, nil, true
		}
		if rest != "" {
			for _, part := range strings.Split(rest, ".") {
				if strings.Trim(part, "0123456789") == "" && part != "" {
					n, _ := strconv.ParseFloat(part, 64)
					pre = append(pre, identifier{number: n})
				} else {
					pre = append(pre, identifier{text: true, written: part})
				}
			}
		}
		return numbers, pre, false
	}
	an, ap, aReleased := key(a)
	bn, bp, bReleased := key(b)
	if c := slices.Compare(an, bn); c != 0 {
		return c
	}
	if aReleased != bReleased {
		if bReleased {
			return -1
		}
		return 1
	}
	return slices.CompareFunc(ap, bp, func(x, y identifier) int {
		switch {
		case x.text != y.text:
			if y.text {
				return -1
			}
			return 1
		case x.text:
			return strings.Compare(x.written, y.written)
		case x.number < y.number:
			return -1
		case x.number > y.number:
			return 1
		}
		return 0
	})
}
