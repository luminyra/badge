package badge

import (
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"
)

// Errors returned by this package. Compare them with [errors.Is]; returned
// errors wrap them with details. A check that returns an error is a denial.
var (
	// ErrDenied is what [Tenant.Require] returns when it evaluated the
	// request and nothing allows it. No other failure matches it, so a
	// service can answer 403 to ErrDenied and 500 or 503 to the rest.
	ErrDenied = errors.New("badge: denied")

	// ErrInvalid reports malformed input: a model that contradicts itself,
	// a tenant, object or subject that is empty or not well formed, or a
	// fact that the model does not allow.
	ErrInvalid = errors.New("badge: invalid")

	// ErrUnknown reports a type, relation or permission that the model does
	// not declare.
	ErrUnknown = errors.New("badge: unknown")

	// ErrLimit reports that a limit ended the search before it was complete:
	// one of [Limits], or the length asked of a listing. A check is then
	// denied, although facts it did not reach might allow it. A listing
	// returns the entries it found together with ErrLimit.
	ErrLimit = errors.New("badge: limit reached")
)

// fail returns kind with details.
func fail(kind error, format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{kind}, args...)...)
}

// maxShown is how many bytes of an untrusted value errors repeat.
const maxShown = 80

// show quotes a value that may come from outside for an error message.
func show(s string) string {
	if len(s) <= maxShown {
		return strconv.Quote(s)
	}
	cut := maxShown
	for cut > maxShown-utf8.UTFMax && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strconv.Quote(s[:cut]) + "..."
}
