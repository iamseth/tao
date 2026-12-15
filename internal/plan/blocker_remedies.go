package plan

// BlockerRemedy is advisory. Argv is absent for manual advice and may contain
// operator placeholders for amendments. Available does not imply admission.
type BlockerRemedy struct {
	Kind         string   `json:"kind"`
	Argv         []string `json:"argv"`
	BreakGlass   bool     `json:"break_glass"`
	Available    bool     `json:"available"`
	Explanation  string   `json:"explanation"`
	Placeholders []string `json:"placeholders"`
}

// BlockerRemedies orders diagnostic advice before recovery and gate replacement.
func BlockerRemedies(category string, slice Slice, planID string) []BlockerRemedy {
	var remedies []BlockerRemedy
	advice := func(kind, explanation string) {
		remedies = append(remedies, BlockerRemedy{Kind: kind, Available: true, Explanation: explanation})
	}
	amendScope := func() {
		remedies = append(remedies, BlockerRemedy{
			Kind: "amend_scope", Available: true,
			Argv:         []string{"tao", "edit", "amend", planID, slice.ID, "--reason-file", "FILE", "--allow-file", "PATH"},
			Placeholders: []string{"FILE", "PATH"},
			Explanation:  "If the path belongs in this slice, supply a reason file and the repository-relative path.",
		})
	}
	switch category {
	case "contract_conflict":
		advice("inspect_conflict", "Compare the conflicting requirements with the slice goal and expected files.")
		amendScope()
	case "invalid_verification_command":
		advice("inspect_gate", "Check the declared command, working directory and supported arguments.")
	case "verification_environment":
		advice("restore_prerequisites", "Identify and restore the missing verification prerequisites.")
	case "out_of_scope_gate_failure":
		advice("inspect_paths", "Compare failing paths with expected files and plan-owned files.")
		amendScope()
	}
	replace := BlockerRemedy{
		Kind: "replace_gate", Available: slice.VerificationRepair == nil, BreakGlass: true,
		Argv:         []string{"tao", "edit", "amend", planID, slice.ID, "--reason-file", "FILE", "--replace-verification-command", "OLD", "--with", "NEW"},
		Placeholders: []string{"FILE", "OLD", "NEW"},
		Explanation:  "Replacing a gate can change coverage. Supply a reason file, the exact old command and its replacement.",
	}
	if !replace.Available {
		replace.Explanation = "Generated repair gates are frozen; replacing a gate can change coverage."
	}
	return append(remedies,
		BlockerRemedy{Kind: "continue", Available: true, Argv: []string{"tao", "run", "--continue", planID}, Explanation: "Continue after resolving the blocker."},
		BlockerRemedy{Kind: "show", Available: true, Argv: []string{"tao", "show", planID}, Explanation: "Inspect the plan and its current status."},
		replace,
	)
}

// BlockerPathScope describes one path without deciding blocker eligibility.
func BlockerPathScope(path string, expected, owned []string, ownershipKnown bool) string {
	failing := []string{path}
	if BlockerPathsWithinSliceScope(failing, expected, nil) {
		return "expected_files"
	}
	if !ownershipKnown || normalizeBlockerPath(path) == "" {
		return "unknown"
	}
	if BlockerPathsWithinSliceScope(failing, nil, owned) {
		return "plan_owned"
	}
	return "outside"
}
