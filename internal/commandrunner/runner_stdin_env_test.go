package commandrunner

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestStdinNilForPlainContext(t *testing.T) {
	t.Parallel()
	if got := Stdin(context.Background()); got != nil {
		t.Fatalf("Stdin(plain) = %v, want nil", got)
	}
}

func TestDefaultLocalFeedsContextStdin(t *testing.T) {
	t.Parallel()
	input := []byte("first\x00second\nthird\x00")
	ctx := WithStdin(context.Background(), bytes.NewReader(input))
	if Stdin(ctx) == nil {
		t.Fatal("Stdin(ctx) = nil after WithStdin")
	}
	var out bytes.Buffer
	if err := DefaultLocal(ctx, t.TempDir(), "sh", []string{"-c", "cat"}, &out, nil); err != nil {
		t.Fatalf("DefaultLocal: %v", err)
	}
	if !bytes.Equal(out.Bytes(), input) {
		t.Fatalf("child saw %q, want %q", out.Bytes(), input)
	}
}

func TestDefaultLocalDropsEnvPrefixesBeforeGatePins(t *testing.T) {
	t.Setenv("GIT_TAO_TEST_DROPPED", "inherited")
	t.Setenv("GOFLAGS", "inherited")
	t.Setenv("KEEP_TAO_TEST", "kept")
	// Pins are applied after the prefix drop, so a pinned key with a dropped
	// prefix is still present in the child; gateenv only admits GOFLAGS,
	// GOTOOLCHAIN, and CI, so the pinned key under test is GOFLAGS.
	ctx := WithoutEnvPrefixes(WithGateEnv(context.Background(), map[string]string{"GOFLAGS": "pinned"}), "GIT_", "GO")
	var out bytes.Buffer
	err := DefaultLocal(ctx, t.TempDir(), "sh", []string{"-c", `printf '%s|%s|%s' "${GIT_TAO_TEST_DROPPED-unset}" "${GOFLAGS-unset}" "${KEEP_TAO_TEST-unset}"`}, &out, &out)
	if err != nil {
		t.Fatalf("DefaultLocal: %v\n%s", err, out.String())
	}
	if got := out.String(); got != "unset|pinned|kept" {
		t.Fatalf("child environment = %q, want %q", got, "unset|pinned|kept")
	}
}

func TestDefaultLocalDropsEveryGitPrefixedVariable(t *testing.T) {
	t.Setenv("GIT_TAO_TEST_ONE", "1")
	t.Setenv("GIT_TAO_TEST_TWO", "2")
	ctx := WithoutEnvPrefixes(context.Background(), "GIT_")
	var out bytes.Buffer
	if err := DefaultLocal(ctx, t.TempDir(), "sh", []string{"-c", "env"}, &out, &out); err != nil {
		t.Fatalf("DefaultLocal: %v", err)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "GIT_") {
			t.Fatalf("GIT_ variable leaked to child: %q", line)
		}
	}
}
