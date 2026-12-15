package run

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/view"
)

// ErrCannotStart classifies run-start/validation failures — the plan (or the
// requested continue) is not in a state from which a run may begin. Callers can
// branch on it via errors.Is without matching on message text. The underlying reason text is
// preserved verbatim.
var ErrCannotStart = errors.New("cannot start run")

// BlockedSliceError snapshots diagnostic facts, not permission to continue.
type BlockedSliceError struct {
	PlanID, SliceID, Category, Gate, Note, Log string
	Paths                                      []string
	Cause                                      error
}

// Error provides a plain-text fallback for callers that do not render the blocker view.
func (e *BlockedSliceError) Error() string {
	display := func(value string) string {
		value = strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, value)
		return view.FormatBlockerText(value).Detailed
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Blocked slice %s: %s", display(e.SliceID), display(e.Note))
	if e.Log != "" {
		fmt.Fprintf(&b, " Agent log: %s.", display(e.Log))
	}
	id := display(e.PlanID)
	if strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:-") != "" {
		id = "'" + strings.ReplaceAll(id, "'", "'\\''") + "'"
	}
	fmt.Fprintf(&b, " Resolve this blocker before continuing, then run: tao run --continue %s", id)
	return b.String()
}

func (e *BlockedSliceError) Unwrap() error { return e.Cause }

func NewBlockedSliceError(detail *plan.PlanDetail, sliceID, log string, cause error) *BlockedSliceError {
	block := &BlockedSliceError{PlanID: detail.State.Plan.ID, SliceID: sliceID, Log: log, Cause: cause}
	if slice := completionSlice(detail, sliceID); slice != nil {
		block.Note = slice.BlockerNote
	}
	if event := plan.LatestSliceBlockedEvent(detail, sliceID); event != nil {
		block.Category = event.BlockerCategory
		block.Gate = event.Command
		block.Paths = slices.Clone(event.Paths)
	}
	return block
}

// cannotStartError pairs an exact reason message with the ErrCannotStart
// sentinel so callers can classify via errors.Is while the message is preserved.
type cannotStartError struct {
	msg string
}

func (e *cannotStartError) Error() string { return e.msg }
func (e *cannotStartError) Unwrap() error { return ErrCannotStart }

// cannotStartf builds an ErrCannotStart-classified error with the given reason,
// preserving the reason text exactly.
func cannotStartf(format string, args ...any) error {
	return &cannotStartError{msg: fmt.Sprintf(format, args...)}
}
