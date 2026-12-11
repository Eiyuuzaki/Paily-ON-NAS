// Package paging clamps the page/limit pair shared by every list endpoint.
package paging

const (
	// DefaultLimit applies when the caller omits limit or passes a non-positive one.
	DefaultLimit = 20
	// MaxLimit caps how many rows one response may carry.
	MaxLimit = 200
	// MaxPage bounds the page number. Without an upper bound a large enough page
	// makes (page-1)*limit wrap into a negative OFFSET, which PostgreSQL rejects
	// and which any in-memory slice of the result would panic on.
	MaxPage = 1_000_000
)

// Normalise clamps page and limit to the ranges the list endpoints use.
//
// These eight lines existed verbatim in internal/node, internal/source and
// internal/api/handler. All three agreed, which is exactly why nothing would ever
// flag them: the next change to a page size would land in one copy and the
// endpoints would quietly start paginating differently.
func Normalise(page, limit int) (int, int) {
	if page < 1 {
		page = 1
	}
	if page > MaxPage {
		page = MaxPage
	}
	if limit < 1 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	return page, limit
}
