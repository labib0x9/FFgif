package httpx

import "strings"

// IfMatch returns the entity tag from an If-Match header without its
// quotes or weak prefix, so `"t"`, `W/"t"` and the bare `t` all compare
// equal to the ETag the server issued.
func IfMatch(header string) string {
	v := strings.TrimSpace(header)
	v = strings.TrimPrefix(v, "W/")
	if len(v) >= 2 && strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) {
		v = v[1 : len(v)-1]
	}
	return v
}
