package utils

import (
	"os/user"
	"testing"
)

func TestGetHome(t *testing.T) {
	tests := []struct {
		name   string
		lookup func() (*user.User, error)
		want   string
	}{
		{
			name:   "user ID without a passwd entry falls back to HOME",
			lookup: func() (*user.User, error) { return nil, user.UnknownUserIdError(12345) },
			want:   "/from-env",
		},
		{
			name:   "passwd entry wins over a different HOME",
			lookup: func() (*user.User, error) { return &user.User{HomeDir: "/from-passwd"}, nil },
			want:   "/from-passwd",
		},
	}

	original := currentUser
	t.Cleanup(func() { currentUser = original })

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// os.UserHomeDir reads USERPROFILE instead of HOME on Windows.
			t.Setenv("HOME", "/from-env")
			t.Setenv("USERPROFILE", "/from-env")
			currentUser = tt.lookup

			if got := GetHome(); got != tt.want {
				t.Errorf("GetHome() = %q, want %q", got, tt.want)
			}
		})
	}
}
