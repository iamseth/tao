package issueprovider_test

import (
	"slices"
	"testing"

	"github.com/iamseth/tao/internal/issueprovider"
	"github.com/iamseth/tao/internal/issueprovider/contracttest"
)

func TestPagedProvider(t *testing.T) {
	p := &pagedFake{lookupFake: lookupFake{records: records()}}
	want := records()
	contracttest.Check(t, p, want, []issueprovider.Page{
		{Items: want[:2], Next: continuation},
		{Items: want[2:], Done: true},
	})
	if !slices.Equal(p.cursors, []string{"", continuation}) {
		t.Fatalf("page requests = %q", p.cursors)
	}
}

func TestLookupOnlyProvider(t *testing.T) {
	p := &lookupFake{records: records()}
	want := records()
	contracttest.Check(t, p, want, nil)
	if p.calls != len(want) || !slices.Equal(p.records, want) {
		t.Fatalf("lookup-only provider changed: calls = %d, records = %+v", p.calls, p.records)
	}
}
