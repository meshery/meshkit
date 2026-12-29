package utils

import (
	"os/user"
	"testing"
)

func TestGetHome(t *testing.T) {
	tests := []struct {
		name   string
		lookup func() (*user.User, error)
		env    string
		want   string
	}{
		{
			name:   "user ID without a passwd entry falls back to the environment",
			lookup: func() (*user.User, error) { return nil, user.UnknownUserIdError(12345) },
			env:    "/from-env",
			want:   "/from-env",
		},
		{
			name:   "user ID without a passwd entry and an empty environment gives an empty path",
			lookup: func() (*user.User, error) { return nil, user.UnknownUserIdError(12345) },
			env:    "",
			want:   "",
		},
		{
			name:   "nil user without an error falls back to the environment",
			lookup: func() (*user.User, error) { return nil, nil },
			env:    "/from-env-nil-user",
			want:   "/from-env-nil-user",
		},
		{
			name:   "passwd entry wins over a different environment value",
			lookup: func() (*user.User, error) { return &user.User{HomeDir: "/from-passwd"}, nil },
			env:    "/from-env",
			want:   "/from-passwd",
		},
	}

	original := currentUser
	t.Cleanup(func() { currentUser = original })

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// os.UserHomeDir reads USERPROFILE instead of HOME on Windows.
			t.Setenv("HOME", tt.env)
			t.Setenv("USERPROFILE", tt.env)
			currentUser = tt.lookup

			if got := GetHome(); got != tt.want {
				t.Errorf("GetHome() = %q, want %q", got, tt.want)
			}
		})
	}
}
