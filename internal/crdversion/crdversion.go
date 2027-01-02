// Package crdversion ranks the versions of a CustomResourceDefinition.
//
// utils/component picks the version a component is generated from, and
// utils/kubernetes picks the version of the same CRD to watch. Meshery matches
// the two by their exact apiVersion, so both have to rank versions with Compare.
package crdversion

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/version"
)

// dateVersionRegex matches date-based CRD version names such as those used by
// Azure Service Operator: v1api20210401, v1api20200801preview,
// v1api20210401storage, v20250601, v20250601preview, and v20250601storage.
var dateVersionRegex = regexp.MustCompile(`^v(?:(\d+)api)?(\d{8})(preview|storage)?$`)

// kubeVersionPattern matches standard Kubernetes version names (v1, v1beta2,
// v1alpha1) so they compare transitively against date-based versions.
var kubeVersionPattern = regexp.MustCompile(`^v(\d+)(?:(alpha|beta)\d+)?$`)

type parsedDateVersion struct {
	hasAPIPrefix bool
	major        int
	date         string
	preview      bool
	storage      bool
}

func parseDateVersion(name string) (parsedDateVersion, bool) {
	matches := dateVersionRegex.FindStringSubmatch(name)
	if len(matches) != 4 {
		return parsedDateVersion{}, false
	}
	if _, err := time.Parse("20060102", matches[2]); err != nil {
		return parsedDateVersion{}, false
	}
	parsed := parsedDateVersion{
		date:    matches[2],
		preview: matches[3] == "preview",
		storage: matches[3] == "storage",
	}
	if matches[1] != "" {
		major, err := strconv.Atoi(matches[1])
		if err != nil {
			return parsedDateVersion{}, false
		}
		parsed.hasAPIPrefix = true
		parsed.major = major
	}
	return parsed, true
}

func kubeVersionStability(name string) (int, bool) {
	matches := kubeVersionPattern.FindStringSubmatch(name)
	if len(matches) != 3 {
		return 0, false
	}
	switch matches[2] {
	case "alpha":
		return 0, true
	case "beta":
		return 1, true
	default:
		return 2, true
	}
}

// Compare orders CRD version names with a strict weak order so the
// chosen version does not depend on the order of spec.versions.
//
// Internal storage-suffixed date versions (such as v1api20240901storage) always
// rank lowest. Standard Kubernetes versions keep their
// CompareKubeAwareVersionStrings ranking. Date-based versions (such as Azure
// Service Operator's v1api20230101, v1api20200801preview, and v20250601) prefer
// stable over preview, then the newest calendar date (outranking the API major
// prefix because the date identifies the Azure API release), then unprefixed
// over api-prefixed names, then the higher API major version.
func Compare(a, b string) int {
	if a == b {
		return 0
	}
	da, aDate := parseDateVersion(a)
	db, bDate := parseDateVersion(b)
	if da.storage != db.storage {
		if da.storage {
			return -1
		}
		return 1
	}
	if !aDate && !bDate {
		return version.CompareKubeAwareVersionStrings(a, b)
	}

	aStab, aKnown := 0, aDate
	if aDate {
		if da.preview {
			aStab = 1
		} else {
			aStab = 2
		}
	} else {
		aStab, aKnown = kubeVersionStability(a)
	}

	bStab, bKnown := 0, bDate
	if bDate {
		if db.preview {
			bStab = 1
		} else {
			bStab = 2
		}
	} else {
		bStab, bKnown = kubeVersionStability(b)
	}

	if aKnown != bKnown {
		if aKnown {
			return 1
		}
		return -1
	}
	if !aKnown {
		return version.CompareKubeAwareVersionStrings(a, b)
	}
	if aStab != bStab {
		return aStab - bStab
	}
	// Within the same stability tier, non-date Kubernetes versions rank ahead
	// of date-based versions to preserve a transitive total order.
	if aDate != bDate {
		if aDate {
			return -1
		}
		return 1
	}
	if da.date != db.date {
		// Compare date before API major because the calendar date identifies
		// the Azure API release (e.g. v1api20240901 is newer than v2api20230101).
		return strings.Compare(da.date, db.date)
	}
	if da.hasAPIPrefix != db.hasAPIPrefix {
		if da.hasAPIPrefix {
			return -1
		}
		return 1
	}
	if da.major != db.major {
		return da.major - db.major
	}
	return version.CompareKubeAwareVersionStrings(a, b)
}
