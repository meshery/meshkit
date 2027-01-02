package utils

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type dottedStrings []string

// bareLabel matches a tag that ends in a pre-release label with no number
// after it, such as "-rc", ".beta" or "-rc-draft". The label must be a word
// of its own: "src", "Src" and "rclone" hold an "rc" but no label.
var bareLabel = regexp.MustCompile(`(^|[^a-zA-Z])(alpha|beta|rc)([^a-zA-Z0-9][^0-9]*)?$`)

// rankWord matches the words that cleanup replaces with a rank number.
var rankWord = regexp.MustCompile(`alpha|beta|rc|stable`)

func (d dottedStrings) Less(i, j int) bool {
	si := cleanup(d[i])
	sj := cleanup(d[j])
	siarr := strings.Split(si, ".")
	sjarr := strings.Split(sj, ".")
	// A tag without a digit, such as "latest" or "nightly-rc", is no version,
	// so it sorts before every tag that has one and is never taken as the
	// newest release. "chart.v2.0.0" has a version, though no digit starts it.
	if versionI, versionJ := hasDigit(d[i]), hasDigit(d[j]); versionI != versionJ {
		return versionJ
	}
	// A pre-release label with no number leaves an empty last segment ("rc"
	// becomes "1.0.0.2."). It ranks after every number, so a bare label sorts
	// after all its numbered forms, as "alpha" already sorts after "alpha.1".
	bareI := bareSegment(d[i], siarr)
	bareJ := bareSegment(d[j], sjarr)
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
		if i == bareI || i == bareJ {
			if bareI == bareJ {
				continue
			}
			return i == bareJ
		}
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

// bareSegment returns the index of the empty last segment that a bare
// pre-release label leaves, or -1 if there is none. Only a label behind a
// version can be bare: a tag with no version, such as "nightly-rc", has no bare
// label, so two such tags keep the order their digits give them. A word that is
// no label, as in "v1.0.0.dev", also leaves an empty last segment; it is read
// as 0, as before, so the tag stays below its release.
func bareSegment(tag string, segments []string) int {
	last := len(segments) - 1
	if last > 0 && segments[last] == "" && hasDigit(tag) && bareLabel.MatchString(tag) {
		return last
	}
	return -1
}

func hasDigit(s string) bool {
	return strings.ContainsAny(s, "0123456789")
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
	// A dot before the first digit separates no version numbers: in
	// "chart.v2.0.0" it left an empty first segment, read as major 0. It is
	// read like the hyphen in "chart-v2.0.0" instead. A prefix that still holds
	// a rank word here (a leading "stable" has moved to the end) keeps its
	// dots: in "unstable.0.1.0" the dot keeps the 4 of "stable" apart from the
	// version.
	if first := strings.IndexAny(s, "0123456789"); first > 0 && !rankWord.MatchString(s[:first]) {
		s = strings.ReplaceAll(s[:first], ".", "-") + s[first:]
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
	return s1
}

// SortDottedStringsByDigits takes version-like dot separated digits in string format and returns them in sorted normalized form.
// Takes [v1.4.3,0.9.3,v0.0.0]=> returns [v0.0.0,0.9.3,v1.4.3]
// This function ignores all letters except for:
// - numeric digits
// - alpha, beta, rc, stable
// For the same version, stable is preferred over edge
// A tag without a digit, such as latest, sorts before every version.
// A dot before the first digit, as in chart.v2.0.0, is read like a hyphen, unless
// alpha, beta, rc or a stable that does not start the tag stands before that digit.
func SortDottedStringsByDigits(s []string) []string {
	s1 := dottedStrings(s)
	sort.Sort(s1)
	return s1
}
