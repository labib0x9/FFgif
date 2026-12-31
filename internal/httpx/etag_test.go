package httpx

import "testing"

func TestIfMatch(t *testing.T) {
	cases := map[string]string{
		`"2026-01-02T03:04:05Z"`:   "2026-01-02T03:04:05Z",
		`W/"2026-01-02T03:04:05Z"`: "2026-01-02T03:04:05Z",
		`2026-01-02T03:04:05Z`:     "2026-01-02T03:04:05Z",
		`  "x"  `:                  "x",
		`"`:                        `"`,
		``:                         ``,
	}
	for in, want := range cases {
		if got := IfMatch(in); got != want {
			t.Errorf("IfMatch(%q) = %q, want %q", in, got, want)
		}
	}
}
