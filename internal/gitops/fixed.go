package gitops

import (
	"bytes"
	"context"
	"io"

	"github.com/iamseth/tao/internal/commandrunner"
)

// RunFixed runs Git with fixed, Tao-constructed arguments in root through
// runner (commandrunner.DefaultLocal when nil) and returns raw untrimmed
// stdout and stderr with the runner's error unchanged. A non-nil stdin is
// carried to the child through commandrunner.WithStdin. It exists so the few
// sites that need raw Git output can still share the runner's cancellation
// and environment handling; it is not for agent- or user-supplied arguments.
func RunFixed(ctx context.Context, runner commandrunner.Runner, root string, stdin io.Reader, args ...string) (stdout string, stderr string, err error) {
	if runner == nil {
		runner = commandrunner.DefaultLocal
	}
	if stdin != nil {
		ctx = commandrunner.WithStdin(ctx, stdin)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	err = runner(ctx, "", "git", append([]string{"-C", root}, args...), &stdoutBuf, &stderrBuf)
	return stdoutBuf.String(), stderrBuf.String(), err
}
