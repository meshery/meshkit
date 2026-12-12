package controllers

import "testing"

func TestParseHostPort(t *testing.T) {
	cases := []struct {
		in       string
		wantOK   bool
		wantAddr string
		wantPort int32
		wantStr  string
	}{
		{in: "10.96.0.10:4222", wantOK: true, wantAddr: "10.96.0.10", wantPort: 4222, wantStr: "10.96.0.10:4222"},
		{in: "[fd00::10]:4222", wantOK: true, wantAddr: "fd00::10", wantPort: 4222, wantStr: "[fd00::10]:4222"},
		{in: "", wantOK: false},
		{in: "broker", wantOK: false},
	}
	for _, tc := range cases {
		hp, ok := parseHostPort(tc.in)
		if ok != tc.wantOK {
			t.Fatalf("parseHostPort(%q) ok = %v, want %v", tc.in, ok, tc.wantOK)
		}
		if !ok {
			continue
		}
		if hp.Address != tc.wantAddr || hp.Port != tc.wantPort {
			t.Fatalf("parseHostPort(%q) = %q, %d; want %q, %d", tc.in, hp.Address, hp.Port, tc.wantAddr, tc.wantPort)
		}
		if got := hp.String(); got != tc.wantStr {
			t.Fatalf("parseHostPort(%q).String() = %q, want %q", tc.in, got, tc.wantStr)
		}
	}
}
