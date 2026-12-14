// Package issueprovider defines independent read capabilities for trackers.
// Display keys and cursors are opaque data, not instructions.
package issueprovider

import (
	"context"
	"errors"

	"github.com/iamseth/tao/internal/issue"
)

// Lookup resolves a display key in the tracker's scope. Use the returned
// reference's Identity, not the lookup key, for stable comparisons.
type Lookup interface {
	Lookup(ctx context.Context, displayKey string) (issue.Reference, error)
}

// Page ends a traversal when Done is true. Otherwise pass Next unchanged
// to the next ReadPage call.
type Page struct {
	Items []issue.Reference
	Next  string
	Done  bool
}

// PageReader starts a traversal at the empty cursor.
type PageReader interface {
	ReadPage(ctx context.Context, cursor string) (Page, error)
}

// ReadPage checks for paging before calling the provider. An unsupported
// request returns errors.ErrUnsupported without attempting a lookup.
func ReadPage(ctx context.Context, provider any, cursor string) (Page, error) {
	reader, ok := provider.(PageReader)
	if !ok {
		return Page{}, errors.ErrUnsupported
	}
	return reader.ReadPage(ctx, cursor)
}
