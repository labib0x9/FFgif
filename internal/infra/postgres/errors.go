// Error classification, so services need not import the driver.

package postgres

import (
	"errors"

	"github.com/lib/pq"
)

func pqCode(err error) string {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return string(pqErr.Code)
	}
	return ""
}

// IsUniqueViolation reports a UNIQUE or PRIMARY KEY conflict (23505).
func IsUniqueViolation(err error) bool { return pqCode(err) == "23505" }

// IsForeignKeyViolation reports a reference to a missing row (23503).
func IsForeignKeyViolation(err error) bool { return pqCode(err) == "23503" }

// IsInvalidText reports malformed input such as a bad UUID (22P02).
func IsInvalidText(err error) bool { return pqCode(err) == "22P02" }
