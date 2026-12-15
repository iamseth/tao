package plan

import (
	"reflect"
	"testing"
)

func TestBlockerRemedies(t *testing.T) {
	const id = "20261214-192603-structured-run-blockers"
	scope := BlockerRemedy{
		Kind: "amend_scope", Available: true,
		Argv:         []string{"tao", "edit", "amend", id, "002-remedies", "--reason-file", "FILE", "--allow-file", "PATH"},
		Placeholders: []string{"FILE", "PATH"},
		Explanation:  "If the path belongs in this slice, supply a reason file and the repository-relative path.",
	}
	resume := BlockerRemedy{
		Kind: "continue", Available: true,
		Argv:        []string{"tao", "run", "--continue", id},
		Explanation: "Continue after resolving the blocker.",
	}
	show := BlockerRemedy{
		Kind: "show", Available: true,
		Argv:        []string{"tao", "show", id},
		Explanation: "Inspect the plan and its current status.",
	}
	replace := BlockerRemedy{
		Kind: "replace_gate", Available: true, BreakGlass: true,
		Argv:         []string{"tao", "edit", "amend", id, "002-remedies", "--reason-file", "FILE", "--replace-verification-command", "OLD", "--with", "NEW"},
		Placeholders: []string{"FILE", "OLD", "NEW"},
		Explanation:  "Replacing a gate can change coverage. Supply a reason file, the exact old command and its replacement.",
	}
	for _, tc := range []struct {
		category string
		lead     []BlockerRemedy
	}{
		{"contract_conflict", []BlockerRemedy{{Kind: "inspect_conflict", Available: true, Explanation: "Compare the conflicting requirements with the slice goal and expected files."}, scope}},
		{"invalid_verification_command", []BlockerRemedy{{Kind: "inspect_gate", Available: true, Explanation: "Check the declared command, working directory and supported arguments."}}},
		{"verification_environment", []BlockerRemedy{{Kind: "restore_prerequisites", Available: true, Explanation: "Identify and restore the missing verification prerequisites."}}},
		{"out_of_scope_gate_failure", []BlockerRemedy{{Kind: "inspect_paths", Available: true, Explanation: "Compare failing paths with expected files and plan-owned files."}, scope}},
		{"future", nil}, {"", nil},
	} {
		t.Run(tc.category, func(t *testing.T) {
			for _, frozen := range []bool{false, true} {
				s := Slice{ID: "002-remedies"}
				last := replace
				if frozen {
					s.VerificationRepair = &VerificationRepairBinding{}
					last.Available = false
					last.Explanation = "Generated repair gates are frozen; replacing a gate can change coverage."
				}
				want := append([]BlockerRemedy{}, tc.lead...)
				want = append(want, resume, show, last)
				if got := BlockerRemedies(tc.category, s, id); !reflect.DeepEqual(got, want) {
					t.Errorf("frozen=%v: got %#v, want %#v", frozen, got, want)
				}
			}
		})
	}
}

func TestBlockerPathScope(t *testing.T) {
	expected := []string{"internal/plan"}
	owned := []string{"internal/plan/a.go", "other/b.go", "other/dir"}
	for _, tc := range []struct {
		path  string
		owned []string
		known bool
		want  string
	}{
		{"internal/plan/a.go", owned, true, "expected_files"},
		{"internal/plan/sub/a.go", nil, false, "expected_files"},
		{"./other/b.go", owned, true, "plan_owned"},
		{"other/dir/file", owned, true, "outside"},
		{"internal/planner/a.go", owned, true, "outside"},
		{"other/b.go", owned, false, "unknown"},
		{"other/b.go", nil, false, "unknown"},
		{"other/b.go", nil, true, "outside"},
		{"../invalid", owned, true, "unknown"},
	} {
		if got := BlockerPathScope(tc.path, expected, tc.owned, tc.known); got != tc.want {
			t.Errorf("%q owned=%v known=%v: got %q, want %q", tc.path, tc.owned, tc.known, got, tc.want)
		}
	}
}
