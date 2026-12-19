//go:build unit

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	testRunner = "my-runner"
	sha40      = "0123456789abcdef0123456789abcdef01234567"
	otherSHA   = "fedcba9876543210fedcba9876543210fedcba98"
	ciFile     = ".github/workflows/ci.yml"
)

var errWriteRefused = errors.New("write refused")

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errWriteRefused }

type testEnv struct {
	env    *environment
	stdout *bytes.Buffer
	stderr *bytes.Buffer
}

func newTestEnv(vars map[string]string) *testEnv {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	environ := make([]string, 0, len(vars))
	for key, value := range vars {
		environ = append(environ, key+"="+value)
	}
	slices.Sort(environ)
	return &testEnv{
		stdout: out,
		stderr: errOut,
		env: &environment{
			stdout:  out,
			stderr:  errOut,
			getenv:  func(key string) string { return vars[key] },
			environ: func() []string { return slices.Clone(environ) },
		},
	}
}

func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
	return root
}

func writeEvent(t *testing.T, payload string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("writing the event payload: %v", err)
	}
	return path
}

func lineOf(t *testing.T, src, needle string) int {
	t.Helper()
	for i, text := range strings.Split(src, "\n") {
		if strings.Contains(text, needle) {
			return i + 1
		}
	}
	t.Fatalf("%q does not occur in the source", needle)
	return 0
}

func execute(t *testing.T, vars map[string]string, args ...string) (int, *testEnv) {
	t.Helper()
	te := newTestEnv(vars)
	return run(t.Context(), args, te.env), te
}

func TestRunWithoutArgumentsPrintsUsageAndFails(t *testing.T) {
	code, te := execute(t, nil)
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if !strings.Contains(te.stderr.String(), "Usage: fleet-baseline <subcommand>") || te.stdout.Len() != 0 {
		t.Fatalf("usage must go to stderr only; stdout %q, stderr %q", te.stdout, te.stderr)
	}
}

func TestRunHelpPrintsUsageToStdout(t *testing.T) {
	for _, arg := range []string{"-h", "-help", "--help", "help"} {
		t.Run(arg, func(t *testing.T) {
			code, te := execute(t, nil, arg)
			if code != exitAccepted {
				t.Fatalf("exit = %d, want %d", code, exitAccepted)
			}
			for _, name := range []string{"policy", "actionlint", "zizmor", "gitleaks", "gate"} {
				if !strings.Contains(te.stdout.String(), "  "+name) {
					t.Fatalf("usage does not list %s:\n%s", name, te.stdout)
				}
			}
			if te.stderr.Len() != 0 {
				t.Fatalf("stderr = %q", te.stderr)
			}
		})
	}
}

func TestRunUnknownSubcommandFails(t *testing.T) {
	for _, arg := range []string{"bogus", "Gate", "gate ", "--version", ""} {
		code, te := execute(t, nil, arg)
		if code != exitError {
			t.Fatalf("run(%q) exit = %d, want %d", arg, code, exitError)
		}
		if !strings.Contains(te.stderr.String(), "unknown subcommand") || !strings.Contains(te.stderr.String(), "Usage:") {
			t.Fatalf("run(%q) stderr = %q", arg, te.stderr)
		}
	}
}

func TestRunDispatchesToEverySubcommand(t *testing.T) {
	for _, sub := range subcommands() {
		te := newTestEnv(nil)
		code := run(t.Context(), []string{sub.name, "--bogus-flag"}, te.env)
		if code != exitError || !strings.Contains(te.stderr.String(), "fleet-baseline "+sub.name) {
			t.Fatalf("%s: exit %d, stderr %q: the subcommand did not receive its arguments", sub.name, code, te.stderr)
		}
	}
}

func TestSubcommandsAreTheFiveBaselineChecks(t *testing.T) {
	names := make([]string, 0, len(subcommands()))
	for _, sub := range subcommands() {
		names = append(names, sub.name)
		if sub.summary == "" || sub.run == nil {
			t.Fatalf("subcommand %s is incomplete", sub.name)
		}
	}
	if want := []string{"policy", "actionlint", "zizmor", "gitleaks", "gate"}; !slices.Equal(names, want) {
		t.Fatalf("subcommands = %v, want %v", names, want)
	}
}

func TestUsageWriteFailureIsAnError(t *testing.T) {
	if got := usage(refusingWriter{}, exitAccepted); got != exitError {
		t.Fatalf("usage exit = %d, want %d", got, exitError)
	}
	te := newTestEnv(nil)
	te.env.stderr = refusingWriter{}
	if got := run(t.Context(), []string{"bogus"}, te.env); got != exitError {
		t.Fatalf("exit = %d, want %d", got, exitError)
	}
}

func TestReportReturnsTheCodeUnlessTheWriteFails(t *testing.T) {
	var out bytes.Buffer
	if got := report(&out, exitViolations, "text\n"); got != exitViolations || out.String() != "text\n" {
		t.Fatalf("report = %d, %q", got, out.String())
	}
	if got := report(refusingWriter{}, exitViolations, "text\n"); got != exitError {
		t.Fatalf("report to a broken writer = %d, want %d", got, exitError)
	}
}

func TestFailPrefixesTheProgramName(t *testing.T) {
	var out bytes.Buffer
	if got := fail(&out, errNeedsEmpty); got != exitError {
		t.Fatalf("fail = %d", got)
	}
	if want := "fleet-baseline: " + errNeedsEmpty.Error() + "\n"; out.String() != want {
		t.Fatalf("fail wrote %q, want %q", out.String(), want)
	}
}

func TestSubcommandHelpFlagExitsCleanly(t *testing.T) {
	for _, sub := range subcommands() {
		code, te := execute(t, nil, sub.name, "-h")
		if code != exitAccepted {
			t.Fatalf("%s -h exit = %d, want %d", sub.name, code, exitAccepted)
		}
		if !strings.Contains(te.stderr.String(), "Usage: fleet-baseline "+sub.name) {
			t.Fatalf("%s -h printed %q", sub.name, te.stderr)
		}
	}
}

func TestSubcommandsRefuseStrayArguments(t *testing.T) {
	for _, sub := range subcommands() {
		code, te := execute(t, nil, sub.name, "stray")
		if code != exitError {
			t.Fatalf("%s stray: exit = %d, want %d", sub.name, code, exitError)
		}
		if !strings.Contains(te.stderr.String(), "Usage: fleet-baseline "+sub.name) {
			t.Fatalf("%s stray printed %q", sub.name, te.stderr)
		}
	}
}
