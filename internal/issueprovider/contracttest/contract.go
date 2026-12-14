// Package contracttest checks tracker read capabilities against offline fixtures.
package contracttest

import (
	"errors"
	"slices"
	"testing"

	"github.com/iamseth/tao/internal/issue"
	"github.com/iamseth/tao/internal/issueprovider"
)

// Check resolves each expected display key and checks the exact page sequence.
// Pass nil pages for a lookup-only fixture. Keep expectations independent of
// the provider's mutable data.
func Check(t *testing.T, provider issueprovider.Lookup, want []issue.Reference, pages []issueprovider.Page) {
	t.Helper()
	ctx := t.Context()
	for _, ref := range want {
		got, err := provider.Lookup(ctx, ref.DisplayKey)
		if err != nil || got != ref {
			t.Fatalf("lookup %q = %+v, %v; want %+v", ref.DisplayKey, got, err, ref)
		}
	}
	if pages == nil {
		if _, err := issueprovider.ReadPage(ctx, provider, ""); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("paging error = %v; want unsupported", err)
		}
		return
	}

	remaining := make(map[issue.Identity]bool, len(want))
	for _, ref := range want {
		remaining[ref.Identity] = true
	}
	var cursor string
	for i, expected := range pages {
		got, err := issueprovider.ReadPage(ctx, provider, cursor)
		if err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
		if got.Done != expected.Done || got.Done != (i == len(pages)-1) ||
			got.Next != expected.Next || !slices.Equal(got.Items, expected.Items) {
			t.Fatalf("page %d = %+v; want %+v with only the last page terminal", i, got, expected)
		}
		for _, ref := range got.Items {
			if !remaining[ref.Identity] {
				t.Fatalf("page %d: duplicate or unexpected identity %+v", i, ref.Identity)
			}
			delete(remaining, ref.Identity)
		}
		cursor = got.Next
	}
	if len(pages) == 0 || len(remaining) != 0 {
		t.Fatalf("incomplete traversal: %d pages, missing identities %v", len(pages), remaining)
	}
}
