package crdversion

import "testing"

func TestCompareIsTransitive(t *testing.T) {
	versions := []string{
		"v1",
		"v20220101",
		"v1api20240901",
		"v2api20230101",
		"v1api20250101preview",
		"v1api20240901storage",
		"v20250601storage",
		"v1beta1",
		"v1alpha1",
		"custom",
	}
	for _, s := range []string{"v1api20240901storage", "v20250601storage"} {
		for _, other := range []string{"v1api20200801preview", "v1alpha1", "custom"} {
			if got := Compare(s, other); got >= 0 {
				t.Errorf("expected storage version %q to rank below %q, got %d", s, other, got)
			}
		}
	}
	for _, a := range versions {
		if got := Compare(a, a); got != 0 {
			t.Errorf("Compare(%q, %q) = %d, want 0", a, a, got)
		}
		for _, b := range versions {
			ab := Compare(a, b)
			ba := Compare(b, a)
			if (ab > 0 && ba >= 0) || (ab < 0 && ba <= 0) || (ab == 0 && ba != 0) {
				t.Errorf("antisymmetry violated: cmp(%q,%q)=%d, cmp(%q,%q)=%d", a, b, ab, b, a, ba)
			}
			for _, c := range versions {
				bc := Compare(b, c)
				ac := Compare(a, c)
				if ab > 0 && bc > 0 && ac <= 0 {
					t.Errorf("transitivity violated: %q > %q > %q but cmp(%q,%q)=%d", a, b, c, a, c, ac)
				}
			}
		}
	}
}
