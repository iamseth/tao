package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/iamseth/tao/internal/gitops"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/run"
	"github.com/iamseth/tao/internal/theme"
	planview "github.com/iamseth/tao/internal/view"
)

type blockerView struct {
	Slice    string               `json:"slice"`
	Category string               `json:"category"`
	Gate     string               `json:"gate"`
	Note     string               `json:"note"`
	Log      string               `json:"log"`
	Paths    []blockerPath        `json:"paths"`
	Remedies []plan.BlockerRemedy `json:"remedies"`
}

type blockerPath struct {
	Path  string `json:"path"`
	Scope string `json:"scope"`
}

// Only enrich the typed snapshot with advisory scope and remedy information.
// In particular, never guess a log path from agent text or older events.
func (a App) projectBlocker(ctx context.Context, detail *plan.PlanDetail, blocked *run.BlockedSliceError) blockerView {
	slice := plan.Slice{ID: blocked.SliceID}
	if detail != nil && detail.State.Plan.ID == blocked.PlanID {
		if current := runSliceByID(detail, blocked.SliceID); current != nil {
			slice = *current
		}
	}
	view := blockerView{
		Slice: blocked.SliceID, Category: blocked.Category, Gate: blocked.Gate,
		Note: blocked.Note, Log: blocked.Log,
		Paths:    make([]blockerPath, 0, len(blocked.Paths)),
		Remedies: plan.BlockerRemedies(blocked.Category, slice, blocked.PlanID),
	}
	for i := range view.Remedies {
		r := &view.Remedies[i]
		if r.Argv == nil {
			r.Argv = []string{}
		}
		if r.Placeholders == nil {
			r.Placeholders = []string{}
		}
	}
	var owned []string
	var probed, known bool
	for _, path := range blocked.Paths {
		// With an empty known set, only a valid, non-expected path is outside.
		if !probed && plan.BlockerPathScope(path, slice.ExpectedFiles, nil, true) == "outside" {
			probed = true
			owned, known = a.blockerOwnership(ctx, detail, slice)
		}
		view.Paths = append(view.Paths, blockerPath{path, plan.BlockerPathScope(path, slice.ExpectedFiles, owned, known)})
	}
	return view
}

var blockerBase = regexp.MustCompile(`^[a-fA-F0-9]{7,64}$`)

func (a App) blockerOwnership(ctx context.Context, detail *plan.PlanDetail, slice plan.Slice) ([]string, bool) {
	root, base := slice.ExecutionRoot, plan.PlanOwnershipBase(detail)
	if slice.Status != plan.StatusBlocked || !filepath.IsAbs(root) || !blockerBase.MatchString(base) {
		return nil, false
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil, false
	}
	owned, err := gitops.NewClient(root, a.CommandRunner).ChangedFilesExact(ctx, base+"..HEAD")
	return owned, err == nil
}

func blockerText(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)
	return planview.FormatBlockerText(value).Detailed
}

var blockerBareArg = regexp.MustCompile(`^[a-zA-Z0-9_./:-]+$`)

func blockerCommand(argv []string) string {
	args := make([]string, len(argv))
	for i, arg := range argv {
		if len(arg) <= 320 && blockerBareArg.MatchString(arg) {
			args[i] = arg
			continue
		}
		if len(arg) > 320 || strings.ContainsFunc(arg, func(r rune) bool { return !unicode.IsPrint(r) }) {
			arg = blockerText(arg)
		}
		args[i] = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
	}
	return strings.Join(args, " ")
}

func renderBlocker(view blockerView, p theme.Palette) string {
	var b strings.Builder
	muted := func(s string) string { return p.Paint(theme.RoleDetailMuted, s) }
	field := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&b, "\n%s %s", muted(label), blockerText(value))
		}
	}
	if p.Profile != theme.ProfileNone {
		b.WriteString(theme.Bold)
	}
	b.WriteString(p.Paint(theme.RoleWarn, "Blocked slice "+blockerText(view.Slice)))
	field("Category:", view.Category)
	field("Gate:", view.Gate)
	for i, path := range view.Paths {
		if i == 64 {
			fmt.Fprintf(&b, "\n  … %d more paths", len(view.Paths)-i)
			break
		}
		fmt.Fprintf(&b, "\n%s %s", muted("Path:"), p.Paint(theme.RoleWarn, blockerText(path.Path)+" ("+path.Scope+")"))
	}
	fmt.Fprintf(&b, "\n%s %s\n\n%s", muted("Agent note:"), p.Paint(theme.RoleDetailSecondary, blockerText(view.Note)), muted("What you can do:"))
	var inspect string
	for _, r := range view.Remedies {
		if r.Kind == "show" {
			inspect = blockerCommand(r.Argv)
			continue
		}
		explanation := r.Explanation
		if !r.Available {
			explanation = "unavailable: " + explanation
		}
		if r.BreakGlass {
			explanation = muted("Break glass — " + explanation)
		}
		fmt.Fprintf(&b, "\n  - %s", explanation)
		if r.Available && len(r.Argv) > 0 {
			command := blockerCommand(r.Argv)
			if len(r.Placeholders) > 0 {
				fmt.Fprintf(&b, "\n    %s", muted("Replace: "+strings.Join(r.Placeholders, ", ")))
			}
			role := theme.RoleAccent
			if r.BreakGlass {
				role = theme.RoleDetailMuted
			}
			fmt.Fprintf(&b, "\n    %s", p.Paint(role, command))
		}
	}
	if inspect != "" {
		fmt.Fprintf(&b, "\n\n%s %s", muted("Inspect:"), p.Paint(theme.RoleAccent, inspect))
	}
	field("Agent log:", view.Log)
	return b.String()
}
