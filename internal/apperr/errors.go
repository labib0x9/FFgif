package apperr

import "errors"

var (
	ErrHashGenFailed      = errors.New("password hash generation failed")
	ErrPasswordMismatched = errors.New("password mismatched")
	ErrPasswordUnchanged  = errors.New("new password is the same as the current one")
	ErrTableUpdateFailed  = errors.New("database update failed")
	ErrCacheSetFailed     = errors.New("cache set failed")
	ErrCacheGetFailed     = errors.New("cache get failed")
	ErrMessageQueueFailed = errors.New("message publish failed")
	// ErrETagMismatch means an If-Match precondition did not hold.
	ErrETagMismatch = errors.New("etag validation failed")
)
