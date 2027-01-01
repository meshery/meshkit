package utils

import "testing"

func TestExtractDomainFromURL(t *testing.T) {
	tests := []struct {
		location string
		want     string
	}{
		{location: "https://www.example.com/path", want: "example.com"},
		{location: "https://www.example.co.uk/path", want: "example.co.uk"},
		{location: "https://127.0.0.1:8080/path", want: "127.0.0.1"},
		{location: "http://[::1]:8080/path", want: "::1"},
		{location: "http://localhost:8080/path", want: "localhost"},
	}

	for _, test := range tests {
		t.Run(test.location, func(t *testing.T) {
			if got := ExtractDomainFromURL(test.location); got != test.want {
				t.Errorf("ExtractDomainFromURL(%q) = %q, want %q", test.location, got, test.want)
			}
		})
	}
}
