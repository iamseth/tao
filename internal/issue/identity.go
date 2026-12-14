// Package issue defines provider-neutral tracker item identities.
package issue

import (
	"errors"
	"strings"
)

// Identity is a stable comparison key. All three components are opaque.
type Identity struct {
	Provider, Instance, ItemID string
}

// Reference pairs an identity with an optional, mutable display key.
// Compare Identity fields, not whole references, to match items.
type Reference struct {
	Identity   Identity
	DisplayKey string
}

// Validate rejects blank components without normalizing their values.
func (id Identity) Validate() error {
	switch {
	case strings.TrimSpace(id.Provider) == "":
		return errors.New("issue provider is required")
	case strings.TrimSpace(id.Instance) == "":
		return errors.New("issue instance is required")
	case strings.TrimSpace(id.ItemID) == "":
		return errors.New("issue item ID is required")
	}
	return nil
}
