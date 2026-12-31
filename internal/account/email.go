package account

import "strings"

// NormalizeEmail trims surrounding space and lower-cases the address, so lookups and
// uniqueness are case-insensitive.
func NormalizeEmail(addr string) string {
	return strings.ToLower(strings.TrimSpace(addr))
}
