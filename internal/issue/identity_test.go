package issue

import "testing"

func TestIdentityRejectsBlankComponents(t *testing.T) {
	for _, blank := range []string{"", " \t\n", "\u2003"} {
		for _, id := range []Identity{
			{Provider: blank, Instance: "host", ItemID: "1"},
			{Provider: "tracker", Instance: blank, ItemID: "1"},
			{Provider: "tracker", Instance: "host", ItemID: blank},
		} {
			if id.Validate() == nil {
				t.Errorf("accepted incomplete identity %+q", id)
			}
		}
	}
}

func TestIdentityPreservesOpaqueValues(t *testing.T) {
	want := Identity{Provider: " Mixed.Case ", Instance: "租户/A:01\t", ItemID: " 00/a+b==\x00 "}
	ref := Reference{Identity: want}
	if err := ref.Identity.Validate(); err != nil {
		t.Fatal(err)
	}
	if ref.Identity != want {
		t.Errorf("got %+q, want %+q", ref.Identity, want)
	}
}

func TestReferenceIdentity(t *testing.T) {
	original := Reference{Identity: Identity{Provider: "tracker", Instance: "host", ItemID: "01"}, DisplayKey: "#7"}
	renamed := original
	renamed.DisplayKey = "new name"
	if original.Identity != renamed.Identity {
		t.Error("renaming the display key changed identity")
	}

	for _, id := range []Identity{
		{Provider: "Tracker", Instance: "host", ItemID: "01"},
		{Provider: "tracker", Instance: "host ", ItemID: "01"},
		{Provider: "tracker", Instance: "host", ItemID: "1"},
	} {
		other := Reference{Identity: id, DisplayKey: original.DisplayKey}
		if original.Identity == other.Identity {
			t.Errorf("shared display key conflated %+q and %+q", original, other)
		}
	}
}
