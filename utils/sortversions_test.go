package utils

import "testing"

type TestCases struct {
	ExpectedArray []string
	PassedArray   []string
}

var testcases = []TestCases{
	{
		PassedArray:   []string{"1.0.0", "0.5.6", "8.9.6"},
		ExpectedArray: []string{"0.5.6", "1.0.0", "8.9.6"},
	},
	{
		PassedArray:   []string{"v1.0.0", "0.5.6", "fasdfv8.9.6"},
		ExpectedArray: []string{"0.5.6", "v1.0.0", "fasdfv8.9.6"},
	},
	{
		PassedArray:   []string{"v1.0.0-alpha", "v1.0.0-alpha-beta", "v1.0.0-alpha-rc", "1.0.0-rc", "1.0.0"},
		ExpectedArray: []string{"v1.0.0-alpha-beta", "v1.0.0-alpha-rc", "v1.0.0-alpha", "1.0.0-rc", "1.0.0"},
	},
	{
		PassedArray:   []string{"v1.0.0.0", "1.0.0"},
		ExpectedArray: []string{"v1.0.0.0", "1.0.0"},
	},
	{
		PassedArray:   []string{"v1.0.0.0-alpha", "asffdsafgaga1.sag0.0######"},
		ExpectedArray: []string{"v1.0.0.0-alpha", "asffdsafgaga1.sag0.0######"},
	},
	{
		PassedArray:   []string{"1.0.0-alpha.beta", "1.0.0-alpha.1"},
		ExpectedArray: []string{"1.0.0-alpha.beta", "1.0.0-alpha.1"},
	},
	{
		PassedArray:   []string{"v1.0.0-stable", "0.9.8", "1.0.0-alpha.1", "v1.0.0-alpha"},
		ExpectedArray: []string{"0.9.8", "1.0.0-alpha.1", "v1.0.0-alpha", "v1.0.0-stable"},
	},
	{
		PassedArray:   []string{"1.0.0", "stable-1.0.0"},
		ExpectedArray: []string{"1.0.0", "stable-1.0.0"},
	},
	{
		PassedArray:   []string{"v1.12.0-rc.1", "1.12.0-beta.2", "1.12.0-beta.1"},
		ExpectedArray: []string{"1.12.0-beta.1", "1.12.0-beta.2", "v1.12.0-rc.1"},
	},
	{
		PassedArray:   []string{"edge-21.12.1", "edge-21.11.4", "stable-2.11.0"},
		ExpectedArray: []string{"stable-2.11.0", "edge-21.11.4", "edge-21.12.1"},
	},
	{
		PassedArray:   []string{"istio-1.10.6", "istio-1.12.0", "0.0.0"},
		ExpectedArray: []string{"0.0.0", "istio-1.10.6", "istio-1.12.0"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc.2", "v1.0.0-rc.1", "v0.11.0-rc.1"},
		ExpectedArray: []string{"v0.11.0-rc.1", "v1.0.0-rc.1", "v1.0.0-rc.2"},
	},
	{
		PassedArray:   []string{"v1.0.0", "v1.0.0-rc1"},
		ExpectedArray: []string{"v1.0.0-rc1", "v1.0.0"},
	},
	{
		PassedArray:   []string{"v2.3.0", "v2.3.0-beta1", "v2.3.0-alpha1"},
		ExpectedArray: []string{"v2.3.0-alpha1", "v2.3.0-beta1", "v2.3.0"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc10", "v1.0.0-rc2", "v1.0.0-beta3", "v1.0.0-rc1"},
		ExpectedArray: []string{"v1.0.0-beta3", "v1.0.0-rc1", "v1.0.0-rc2", "v1.0.0-rc10"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc.2", "v1.0.0-rc1", "v1.0.0"},
		ExpectedArray: []string{"v1.0.0-rc1", "v1.0.0-rc.2", "v1.0.0"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc", "v1.0.0-rc0", "v1.0.0"},
		ExpectedArray: []string{"v1.0.0-rc0", "v1.0.0-rc", "v1.0.0"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc", "v1.0.0-rc4", "v1.0.0-rc3", "v1.0.0"},
		ExpectedArray: []string{"v1.0.0-rc3", "v1.0.0-rc4", "v1.0.0-rc", "v1.0.0"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc", "v1.0.0-rc2147483647"},
		ExpectedArray: []string{"v1.0.0-rc2147483647", "v1.0.0-rc"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc", "v1.0.0-rc2147483648", "v1.0.0-rc4"},
		ExpectedArray: []string{"v1.0.0-rc4", "v1.0.0-rc2147483648", "v1.0.0-rc"},
	},
	{
		// A tag with no version sorts first, so it never becomes the latest version.
		PassedArray:   []string{"v1.1.0", "latest", "v1.0.0"},
		ExpectedArray: []string{"latest", "v1.0.0", "v1.1.0"},
	},
	{
		// The same holds below v0.4: "latest" used to rank above v0.1.0.
		PassedArray:   []string{"v0.1.0", "latest"},
		ExpectedArray: []string{"latest", "v0.1.0"},
	},
	{
		// A label with no version before it is no bare pre-release: "nightly-rc" and "rc" are not the newest tags.
		PassedArray:   []string{"v0.2.4", "nightly-rc", "v0.2.3"},
		ExpectedArray: []string{"nightly-rc", "v0.2.3", "v0.2.4"},
	},
	{
		PassedArray:   []string{"v0.2.4", "rc", "v0.1.0"},
		ExpectedArray: []string{"rc", "v0.1.0", "v0.2.4"},
	},
	{
		// A tag with a digit is a version even if no digit starts it, so "latest" still sorts first.
		PassedArray:   []string{"chart.v2.0.0", "latest", "v0.1.0"},
		ExpectedArray: []string{"latest", "v0.1.0", "chart.v2.0.0"},
	},
	{
		PassedArray:   []string{"beta-2.0.0", "latest"},
		ExpectedArray: []string{"latest", "beta-2.0.0"},
	},
	{
		// A dot before the first digit is read like a hyphen: "chart.v2.0.0" is 2.0.0, not 0.2.0.0.
		PassedArray:   []string{"v3.0.0", "chart.v2.0.0", "v1.0.0"},
		ExpectedArray: []string{"v1.0.0", "chart.v2.0.0", "v3.0.0"},
	},
	{
		PassedArray:   []string{"v.1.0.0", "v0.9.0"},
		ExpectedArray: []string{"v0.9.0", "v.1.0.0"},
	},
	{
		// The same after a leading "stable", which keeps its rank above the plain tag.
		PassedArray:   []string{"stable.v1.0.0", "v1.0.0", "v0.9.0"},
		ExpectedArray: []string{"v0.9.0", "v1.0.0", "stable.v1.0.0"},
	},
	{
		// A prefix that holds a rank word is read as before, with its dots: 0.4.0.1.0 here.
		PassedArray:   []string{"v0.10.0", "unstable.0.1.0"},
		ExpectedArray: []string{"unstable.0.1.0", "v0.10.0"},
	},
	{
		// A word that is no pre-release label is no bare label: these stay below the release and below rc1.
		PassedArray:   []string{"v1.0.0", "v1.0.0.dev"},
		ExpectedArray: []string{"v1.0.0.dev", "v1.0.0"},
	},
	{
		// Nor is an "rc" with a letter just before or after it.
		PassedArray:   []string{"v1.0.0-rc1", "v1.0.0-src"},
		ExpectedArray: []string{"v1.0.0-src", "v1.0.0-rc1"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc1", "v1.0.0-Src"},
		ExpectedArray: []string{"v1.0.0-Src", "v1.0.0-rc1"},
	},
	{
		PassedArray:   []string{"v1.0.0-rc1", "v1.0.0-rclone"},
		ExpectedArray: []string{"v1.0.0-rclone", "v1.0.0-rc1"},
	},
	{
		// A label with a number after it is not bare, even if a word follows.
		PassedArray:   []string{"v1.0.0-rc1", "v1.0.0-rc1.dev"},
		ExpectedArray: []string{"v1.0.0-rc1.dev", "v1.0.0-rc1"},
	},
}

func TestSort(t *testing.T) {
	for _, tc := range testcases {
		SortDottedStringsByDigits(tc.PassedArray)
		if !isEqual(tc.PassedArray, tc.ExpectedArray) {
			t.Fatalf("Test Failed. Expected %+v Got %+v", tc.ExpectedArray, tc.PassedArray)
		}
	}
}

func isEqual(s1 []string, s2 []string) bool {
	for i, s1 := range s1 {
		if s1 != s2[i] {
			return false
		}
	}
	return true
}
