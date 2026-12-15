package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/iamseth/tao/internal/run"
)

type runOutcome struct {
	Status  string       `json:"status"`
	PlanID  string       `json:"plan_id,omitempty"`
	Blocker *blockerView `json:"blocker,omitempty"`
}

func (o runOutcome) write(out io.Writer, cause error) error {
	switch {
	case cause == nil:
		o.Status = "success"
	case o.Blocker != nil:
		o.Status = "blocked"
	default:
		o.Status = "failed"
	}
	if err := json.NewEncoder(out).Encode(o); err != nil {
		return errors.Join(cause, fmt.Errorf("write run outcome: %w", err))
	}
	return cause
}

// ShouldReportError suppresses only a blocker already delivered on stdout.
// A joined write or execution failure still needs reporting.
func ShouldReportError(err error) bool {
	block, ok := err.(*blockedRunMessage) //nolint:errorlint // Inspect the outer result only.
	return err != nil && (!ok || !block.reported)
}

// Do not turn a concurrent failure into recovery guidance just because
// another branch of the error tree contains a blocked slice.
func runBlocker(err error) *run.BlockedSliceError {
	switch e := err.(type) { //nolint:errorlint // Check each independent branch.
	case *run.BlockedSliceError:
		return e
	case interface{ Unwrap() []error }:
		var first *run.BlockedSliceError
		for _, child := range e.Unwrap() {
			block := runBlocker(child)
			if block == nil {
				return nil
			}
			if first == nil {
				first = block
			}
		}
		return first
	case interface{ Unwrap() error }:
		return runBlocker(e.Unwrap())
	}
	return nil
}
