package cli

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/term/cells"
)

func TestListJSONHelp(t *testing.T) {
	for _, command := range []string{"list", "note"} {
		assertCommandOutputContains(t, command+" JSON help", []string{command, "--help"}, "--json", "JSON array", "tao "+command+map[string]string{"list": " --json", "note": " list --json"}[command])
	}
}

func TestUsageRendersGroupedLayout(t *testing.T) {
	var out bytes.Buffer
	if err := (newTestApp(App{Out: &out})).usage(); err != nil {
		t.Fatal(err)
	}

	output := strings.TrimRight(out.String(), "\n")
	wantPrefix := topLevelHelpTagline + "\n\nFind more information at: " + topLevelHelpURL + "\n\n"
	if !strings.HasPrefix(output, wantPrefix) {
		t.Fatalf("usage prefix = %q, want prefix %q", output, wantPrefix)
	}

	lastHeadingIndex := -1
	for _, group := range topLevelCommandGroups {
		heading := group.heading + ":"
		headingIndex := strings.Index(output, heading)
		if headingIndex == -1 {
			t.Fatalf("expected usage to contain group heading %q, got %q", heading, output)
		}
		if headingIndex < lastHeadingIndex {
			t.Fatalf("group heading %q appeared out of order in %q", heading, output)
		}
		lastHeadingIndex = headingIndex

		for _, commandName := range group.commands {
			want := topLevelHelpRow(t, commandName)
			if !strings.Contains(output, want) {
				t.Fatalf("expected usage to contain %q, got %q", want, output)
			}
		}
	}

	wantFooter := "Usage:\n  tao [--plans-dir DIR] <command> [options]\n\n" +
		`Use "tao <command> --help" for more information about a given command.`
	if !strings.Contains(output, wantFooter) {
		t.Fatalf("expected usage footer %q, got %q", wantFooter, output)
	}
}

func TestReadmeDocumentsSelectedPublicCommandMarkers(t *testing.T) {
	readme := readCLIRepositoryFile(t, "README.md")
	uiMetadata := commandByName(uiCommand.name)
	mergeMetadata := commandByName(mergeCommand.name)
	if uiMetadata == nil || mergeMetadata == nil {
		t.Fatalf("README guard requires registered %q and %q commands", uiCommand.name, mergeCommand.name)
	}
	allFlag := registeredCommandFlag(t, mergeMetadata, "all")
	autoEjectFlag := registeredCommandFlag(t, mergeMetadata, "auto-eject")
	markers := []struct {
		metadata *commandMetadata
		line     string
	}{
		{metadata: uiMetadata, line: "tao " + uiMetadata.name},
		{metadata: mergeMetadata, line: "tao " + mergeMetadata.name + " " + allFlag + " " + autoEjectFlag},
	}

	for _, marker := range markers {
		if !strings.Contains(readme, "\n"+marker.line+"\n") {
			t.Errorf("README.md must include the stable command marker %q for registered command %q", marker.line, marker.metadata.name)
		}
	}
}

func registeredCommandFlag(t *testing.T, metadata *commandMetadata, name string) string {
	t.Helper()
	if metadata.registerFlags == nil {
		t.Fatalf("registered command %q has no flags; cannot guard README marker --%s", metadata.name, name)
	}
	flags := flag.NewFlagSet(metadata.name, flag.ContinueOnError)
	metadata.registerFlags(flags)
	registered := flags.Lookup(name)
	if registered == nil {
		t.Fatalf("registered command %q no longer exposes --%s required by README marker", metadata.name, name)
	}
	return "--" + registered.Name
}

func TestCommandHelpRendersOptionsExamplesAndFlaglessCommands(t *testing.T) {
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.Run(context.Background(), []string{"run", "--help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Run pending slices for a Tao plan", "--json", "Blocked runs exit 3", "Examples:", "Options:", "--review-agent", "--max-slices", "--auto-rework", "--max-rework-attempts", "Usage:\n  tao run (r)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected run help to contain %q, got %q", want, out.String())
		}
	}

	out.Reset()
	if err := app.Run(context.Background(), []string{"show", "--help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Show detailed status for a Tao plan", "Examples:", "  tao show my-plan", "Options:", "--json", "Usage:\n  tao show (s) [--json] <plan-id-or-slug>"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected show help to contain %q, got %q", want, out.String())
		}
	}
}

func TestPlanAndExecutionCommandHelpIncludesSubcommandsOptionsAndExamples(t *testing.T) {
	assertCommandOutputContains(t, "report help", []string{"report", "--help"},
		"Export one readable Tao plan", "Options:", "--output", "--planning-only", "--force", "tao report --output -")
	assertCommandOutputContains(t, "park help", []string{"park", "--help"}, "--reason", "tao park", "Lifecycle and merge eligibility remain unchanged")
	assertCommandOutputContains(t, "unpark help", []string{"unpark", "--help"}, "tao unpark", "Repeated operations are no-ops")
	assertCommandOutputContains(t, "abandon help", []string{"abandon", "--help"},
		"Mark an unfinished plan abandoned", "Options:", "--reason", "does not clean branches or worktrees", "tao abandon --reason")
	assertCommandOutputContains(t, "review help", []string{"review", "--help"}, "Options:", "--run", "--review-agent", "Examples:")
}

func TestRepositoryWorkspaceAndMonitoringHelpIncludesSubcommandsAndOptions(t *testing.T) {
	assertCommandOutputContains(t, "config help", []string{"config", "--help"}, "config get", "config set", "config unset", "--global", "--repo", "Environment values mask saved values")
	assertCommandOutputContains(t, "legacy config help", []string{"repo", "--help"}, "Deprecated compatibility adapter; use tao config")
	assertCommandOutputContains(t, "repo help", []string{"repo", "--help"}, "Available Commands:", "list", "show", "doctor")
	assertCommandOutputContains(t, "repo config help", []string{"repo", "config", "--help"}, "--max-rework-attempts", "--rework-escalation-from-attempt", "N|unset", "zero disables", "at least one")
	assertCommandOutputContains(t, "rework help", []string{"rework", "--help"}, "Options:", "--review-agent", "--run")
	assertCommandOutputContains(t, "cleanup help", []string{"cleanup", "--help"}, "Options:", "--dry-run", "--force")
	assertCommandOutputContains(t, "monitor help", []string{"monitor", "--help"}, "non-completed plans across registered repositories", "Heartbeats report process liveness", "--once", "--interval", "tao monitor --interval 5s")
}

func TestPromptSettingsAndOtherHelpIncludesOptions(t *testing.T) {
	assertCommandOutputContains(t, "update help", []string{"update", "--help"},
		"latest stable Tao release", "TAO_UPDATE=off", "Usage:\n  tao update")
	assertCommandOutputContains(t, "prompt help", []string{"prompt", "--help"}, "Render one of Tao's built-in prompt templates", "Options:", "--execution-mode", "Usage:\n  tao prompt (p)")
	assertCommandOutputContains(t, "doctor help", []string{"doctor", "--help"}, "actionable prompt and tool problems", "Options:", "--verbose", "-v", "tao doctor --verbose")
}

func TestCommandHelpRendersSingleDashAliases(t *testing.T) {
	for _, tt := range []struct {
		command string
		alias   string
	}{
		{command: "doctor", alias: "v"},
		{command: "log", alias: "f"},
	} {
		t.Run(tt.command, func(t *testing.T) {
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, Err: &out})
			if err := app.Run(context.Background(), []string{tt.command, "--help"}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "\n  -"+tt.alias+" ") || strings.Contains(out.String(), "\n  --"+tt.alias+" ") {
				t.Fatalf("expected single-dash alias -%s, got %q", tt.alias, out.String())
			}
		})
	}
}

func TestEveryRegisteredCommandRendersPerCommandHelp(t *testing.T) {
	for i := range commandRegistry {
		metadata := &commandRegistry[i]
		t.Run(metadata.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := renderCommandHelp(&out, metadata); err != nil {
				t.Fatal(err)
			}
			output := out.String()
			if strings.TrimSpace(output) == "" {
				t.Fatal("expected non-empty command help")
			}
			if !strings.Contains(output, "Usage:") {
				t.Fatalf("expected command help to contain Usage, got %q", output)
			}
		})
	}
}

func TestRunHandlesHelpCompletionAndUnknownCommand(t *testing.T) {
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.Run(context.Background(), []string{"help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		topLevelHelpTagline,
		"Plan Commands:",
		"Execution Commands:",
		"Usage:\n  tao [--plans-dir DIR] <command> [options]",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected usage to contain %q, got %q", want, out.String())
		}
	}
	for _, commandName := range []string{"cleanup", "run", "repo", "validate", "delete", "monitor", "prompt", "workspace", "completion", "update"} {
		want := topLevelHelpRow(t, commandName)
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected usage to contain %q, got %q", want, out.String())
		}
	}

	out.Reset()
	if err := app.Run(context.Background(), []string{"completion", "zsh"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "#compdef tao") {
		t.Fatalf("expected completion output, got %q", out.String())
	}
	if !strings.Contains(out.String(), "'"+zshEntry(t, "l", "list", "")+"'") {
		t.Fatalf("expected shortest aliases in completion output, got %q", out.String())
	}
	if !strings.Contains(out.String(), "l|li|lis|list)") {
		t.Fatalf("expected list aliases in completion case handling, got %q", out.String())
	}
	if !strings.Contains(out.String(), "co|com|comp|compl|comple|completi|completio|completion)") { //nolint:misspell // intentional completion-prefix fixture
		t.Fatalf("expected completion aliases in completion case handling, got %q", out.String())
	}
	if !strings.Contains(out.String(), "de|del|dele|delet|delete)") {
		t.Fatalf("expected delete aliases in completion case handling, got %q", out.String())
	}
	if !strings.Contains(out.String(), "repo)") || !strings.Contains(out.String(), "'"+zshEntry(t, "show", "repo", "show")+"'") {
		t.Fatalf("expected repo subcommands in completion output, got %q", out.String())
	}
	if !strings.Contains(out.String(), "rev|revi|revie|review)") || strings.Contains(out.String(), "[review mode]") {
		t.Fatalf("expected registry-generated review completion without the removed review mode flag, got %q", out.String())
	}
	for _, want := range []string{
		zshFlagSpec(t, "run", "", "agent", ":agent:(pi claude)"),
		zshFlagSpec(t, "run", "", "session-timeout", ":duration:"),
		zshFlagSpec(t, "run", "", "dangerously-skip-permissions", ""),
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("completion missing %q", want)
		}
	}
	if !strings.Contains(out.String(), "w|wo|wor|work|works|worksp|workspa|workspac|workspace)") || !strings.Contains(out.String(), zshFlagSpec(t, "workspace", "clean", "force-dirty", "")) {
		t.Fatalf("expected workspace aliases and flags in completion output, got %q", out.String())
	}
	for _, want := range []string{
		zshFlagSpec(t, "run", "", "commit-policy", ":policy:(slice none)"),
		zshFlagSpec(t, "prompt", "", "commit-policy", ":policy:(slice none)"),
		zshFlagSpec(t, "run", "", "execution-mode", ":mode:(isolated current)"),
		zshFlagSpec(t, "prompt", "", "execution-mode", ":mode:(isolated current)"),
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected runtime completion %q, got %q", want, out.String())
		}
	}
	if strings.Contains(out.String(), ":policy:(plan ") {
		t.Fatalf("expected completions to omit plan as an executable commit policy, got %q", out.String())
	}

	if err := app.Run(context.Background(), []string{"wat"}); err == nil {
		t.Fatal("expected unknown command error")
	}
}

func TestRunHandlesNoArgsAndGlobalFlagErrors(t *testing.T) {
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Usage:\n  tao") {
		t.Fatalf("expected usage for no args, got %q", out.String())
	}
	if err := app.Run(context.Background(), []string{"--plans-dir"}); err == nil {
		t.Fatal("expected missing plans-dir value error")
	}
	if err := app.Run(context.Background(), []string{"--plans-dir="}); err == nil {
		t.Fatal("expected empty plans-dir value error")
	}
}

func TestCommandHelpReflectsRuntimeEnvDefaults(t *testing.T) {
	t.Setenv("TAO_COMMIT_POLICY", "slice")
	t.Setenv("TAO_EXECUTION_MODE", "current")
	t.Setenv("TAO_PULL_REQUEST", "true")
	t.Setenv("TAO_REVIEW", "false")
	t.Setenv("TAO_DANGEROUSLY_SKIP_PERMISSIONS", "true")
	t.Setenv("TAO_AUTO_REWORK", "true")
	t.Setenv("TAO_MAX_REWORK_ATTEMPTS", "3")

	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.Run(context.Background(), []string{"run", "--help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--commit-policy",
		"automatic commit policy: slice or none (default slice)",
		"execution mode: isolated or current (default current)",
		"create a GitHub pull request after a completed full run (default true)",
		"disable automatic plan review for this run (default true)",
		"deprecated: use --max-rework-attempts (false=0, true=5) (default true)",
		"maximum automatic rework cycles (0 disables) (default 3)",
		"bypass Claude permission checks; compatibility no-op for Pi (default true)",
		"agent runtime: pi or claude (default pi)",
		"session timeout as a Go duration; 0 disables (default 20m0s)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected run help to reflect env default %q, got %q", want, out.String())
		}
	}
	if strings.Contains(out.String(), "plan, slice") || strings.Contains(out.String(), "plan|slice") {
		t.Fatalf("expected run help to omit plan as an executable commit policy, got %q", out.String())
	}

	out.Reset()
	if err := app.Run(context.Background(), []string{"prompt", "--help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"run prompt commit policy: slice or none (default slice)",
		"run prompt execution mode: isolated or current (default current)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected prompt help to reflect env default %q, got %q", want, out.String())
		}
	}
}

func assertCommandOutputContains(t *testing.T, label string, args []string, wants ...string) {
	t.Helper()
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.Run(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	output := out.String()
	for _, want := range wants {
		if !strings.Contains(output, want) {
			t.Fatalf("expected %s to contain %q, got %q", label, want, output)
		}
	}
}

func topLevelHelpRow(t *testing.T, commandName string) string {
	t.Helper()
	metadata := commandByName(commandName)
	if metadata == nil {
		t.Fatalf("unknown command %q", commandName)
	}
	return "  " + cells.Pad(commandName, topLevelCommandNameWidth()+2) + metadata.completionDescription
}

func readCLIRepositoryFile(t *testing.T, relativePath string) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("resolve repository root for %s: get working directory: %v", relativePath, err)
	}
	for dir := filepath.Clean(cwd); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			path := filepath.Join(dir, relativePath)
			contents, err := os.ReadFile(path) //nolint:gosec // The path is rooted at this repository's go.mod.
			if err != nil {
				t.Fatalf("read repository documentation %s: %v", relativePath, err)
			}
			return string(contents)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("resolve repository root for %s from %s: go.mod not found", relativePath, cwd)
		}
	}
}
