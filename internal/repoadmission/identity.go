package repoadmission

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/iamseth/tao/internal/commandrunner"
	"github.com/iamseth/tao/internal/gitops"
)

// identityGit is separate from operation runners: identity lookup must not alter
// consumer command sequences. Tests may replace it when no lookup is running.
var identityGit = func(ctx context.Context, root string) ([]byte, error) {
	// Ambient Git selectors must not redirect admission to a different repository.
	ctx = commandrunner.WithoutEnvPrefixes(ctx, "GIT_")
	stdout, _, err := gitops.RunFixed(ctx, nil, root, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return []byte(stdout), err
}

func identity(ctx context.Context, root string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("repository admission: missing repository root")
	}
	output, err := identityGit(ctx, root)
	if err != nil {
		return "", fmt.Errorf("repository admission: resolve Git common directory: %w", err)
	}
	path := strings.TrimSuffix(string(output), "\n")
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("repository admission: Git common directory is not absolute")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("repository admission: canonicalize Git common directory: %w", err)
	}
	return filepath.Clean(path), nil
}
