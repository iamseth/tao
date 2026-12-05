// Package commandrunner provides shared seams for executing local commands.
package commandrunner

import (
	"context"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/iamseth/tao/internal/gateenv"
)

// SliceCompletionOwnerEnv carries the managed-session token that authorizes
// only the nested `tao slice-complete` handshake. Tao-spawned local commands
// (declared gates, Git) must never inherit it: a leaked token makes nested
// completion code refuse and turns the plan's own tests red inside a session.
const SliceCompletionOwnerEnv = "TAO_SLICE_COMPLETION_OWNER"

// Runner runs a local command with optional stdout and stderr writers.
type Runner func(ctx context.Context, cwd string, name string, args []string, stdout io.Writer, stderr io.Writer) error

type gateEnvKey struct{}

// WithGateEnv captures child-only pins without retaining the caller's map.
func WithGateEnv(ctx context.Context, pins map[string]string) context.Context {
	return context.WithValue(ctx, gateEnvKey{}, maps.Clone(pins))
}

type stdinKey struct{}

// WithStdin carries a child stdin reader on the context so Runner's signature
// stays fixed for every fake; DefaultLocal connects it to the child process.
func WithStdin(ctx context.Context, stdin io.Reader) context.Context {
	return context.WithValue(ctx, stdinKey{}, stdin)
}

// Stdin returns the context-carried child stdin reader, or nil when unset.
func Stdin(ctx context.Context) io.Reader {
	stdin, _ := ctx.Value(stdinKey{}).(io.Reader)
	return stdin
}

type envPrefixesKey struct{}

// WithoutEnvPrefixes makes DefaultLocal drop every inherited environment
// entry whose key starts with one of prefixes (for example "GIT_"). Gate pins
// from WithGateEnv are applied afterwards and are therefore never dropped.
func WithoutEnvPrefixes(ctx context.Context, prefixes ...string) context.Context {
	return context.WithValue(ctx, envPrefixesKey{}, slices.Clone(prefixes))
}

// DefaultLocal executes commands on the local machine.
func DefaultLocal(ctx context.Context, cwd string, name string, args []string, stdout io.Writer, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- callers provide explicit command names and arguments.
	cleanup := configureCommandCancellation(cmd)
	defer cleanup()
	if cwd != "" {
		cmd.Dir = cwd
	}
	environ, err := verificationCacheEnvironmentAt(ctx, cwd, withoutSliceCompletionOwner(os.Environ()))
	if err != nil {
		return err
	}
	// Ordering: the owner token and context-named prefixes are dropped from
	// the inherited environment first, then gate pins are applied, so a pin
	// always wins over a dropped prefix.
	prefixes, _ := ctx.Value(envPrefixesKey{}).([]string)
	environ = withoutEnvPrefixes(environ, prefixes)
	pins, _ := ctx.Value(gateEnvKey{}).(map[string]string)
	cmd.Env, err = gateenv.Apply(environ, pins)
	if err != nil {
		return err
	}
	// A shell can exit while descendants retain its output pipes. Bound Wait's
	// pipe drain too: context cancellation alone does not interrupt that wait
	// after the shell exits. ErrWaitDelay reports incomplete output, and deferred
	// process-group cleanup terminates the remaining descendants on Unix. The
	// bound must also outlast a child forked concurrently by another goroutine,
	// which holds a copy of the pipe until it execs; under heavy process load
	// that window exceeded 100ms and failed ordinary Git queries.
	cmd.WaitDelay = time.Second
	if stdin := Stdin(ctx); stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func withoutEnvPrefixes(environ []string, prefixes []string) []string {
	if len(prefixes) == 0 {
		return environ
	}
	filtered := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		dropped := slices.ContainsFunc(prefixes, func(prefix string) bool {
			return strings.HasPrefix(key, prefix)
		})
		if !dropped {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func withoutSliceCompletionOwner(environ []string) []string {
	filtered := make([]string, 0, len(environ))
	for _, entry := range environ {
		if key, _, _ := strings.Cut(entry, "="); key == SliceCompletionOwnerEnv {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}
