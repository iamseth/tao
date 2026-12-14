package issueprovider_test

import (
	"context"
	"errors"

	"github.com/iamseth/tao/internal/issue"
	"github.com/iamseth/tao/internal/issueprovider"
)

func records() []issue.Reference {
	return []issue.Reference{
		{Identity: issue.Identity{Provider: "fake", Instance: "east", ItemID: "0007"}, DisplayKey: "連絡/β:42"},
		{Identity: issue.Identity{Provider: "fake", Instance: "east", ItemID: "7"}, DisplayKey: " --approve $(exit) "},
		{Identity: issue.Identity{Provider: "fake", Instance: "east", ItemID: "x/y=="}, DisplayKey: "#tiny"},
	}
}

type lookupFake struct {
	records []issue.Reference
	calls   int
}

func (p *lookupFake) Lookup(_ context.Context, displayKey string) (issue.Reference, error) {
	p.calls++
	for _, ref := range p.records {
		if ref.DisplayKey == displayKey {
			return ref, nil
		}
	}
	return issue.Reference{}, errors.New("unknown display key")
}

const continuation = " +opaque/%2F== "

type pagedFake struct {
	lookupFake
	cursors []string
}

func (p *pagedFake) ReadPage(_ context.Context, cursor string) (issueprovider.Page, error) {
	p.cursors = append(p.cursors, cursor)
	switch cursor {
	case "":
		return issueprovider.Page{Items: p.records[:2], Next: continuation}, nil
	case continuation:
		return issueprovider.Page{Items: p.records[2:], Done: true}, nil
	default:
		return issueprovider.Page{}, errors.New("unexpected cursor")
	}
}
