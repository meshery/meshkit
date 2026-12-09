package utils

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

type dottedStrings []string

func (d dottedStrings) Less(i, j int) bool {
	si := cleanup(d[i])
	sj := cleanup(d[j])
	siarr := strings.Split(si, ".")
	sjarr := strings.Split(sj, ".")
	diff := len(siarr) - len(sjarr)

	//Making boths strings the same length
	if diff > 0 {
		for diff != 0 {
			sjarr = append(sjarr, "3")
			diff--
		}
	} else {
		for diff != 0 {
			siarr = append(siarr, "3")
			diff++
		}
	}
	// The string will both be the same length
	for i := range siarr {
		//We can be sure that siarr and sjarr are numeric string array, hence Atoi can be safely used
		p, _ := strconv.Atoi(siarr[i])
		q, _ := strconv.Atoi(sjarr[i])
		if p < q {
			return true
		}
		if q < p {
			return false
		}
	}
	return false
}

func (d dottedStrings) Len() int {
	return len(d)
}
func (d dottedStrings) Swap(i, j int) {
	d[i], d[j] = d[j], d[i]
}
func cleanup(s string) string {
	if strings.HasPrefix(s, "stable") {
		s = strings.TrimPrefix(s, "stable")
		s += "stable"
	}
	// Keep the number after a pre-release label in its own segment, so that
	// "rc1" becomes ".2.1" and not ".21", which would rank above the release.
	s = strings.ReplaceAll(s, "alpha", ".0.")
	s = strings.ReplaceAll(s, "beta", ".1.")
	s = strings.ReplaceAll(s, "rc", ".2.")
	// "rc.2" became ".2..2"; collapse the dots so it matches "rc2".
	s = strings.ReplaceAll(s, "..", ".")
	s = strings.ReplaceAll(s, "stable", ".4")
	s1 := ""
	for _, s := range s {
		if (s >= 48 && s <= 57) || s == 46 {
			s1 += string(s)
		}
	}
	// A label with no number ends in a dot ("rc" becomes ".2."). Give it the
	// largest number, so a bare label sorts after every numbered form of it, as
	// "alpha" already sorts after "alpha.1", and never ties with one such as "rc3".
	if strings.HasSuffix(s1, ".") {
		s1 += strconv.Itoa(math.MaxInt32)
	}
	return s1
}

// SortDottedStringsByDigits takes version-like dot separated digits in string format and returns them in sorted normalized form.
// Takes [v1.4.3,0.9.3,v0.0.0]=> returns [v0.0.0,0.9.3,v1.4.3]
// This function ignores all letters except for:
// - numeric digits
// - alpha, beta, rc, stable
// For the same version, stable is preferred over edge
func SortDottedStringsByDigits(s []string) []string {
	s1 := dottedStrings(s)
	sort.Sort(s1)
	return s1
}
