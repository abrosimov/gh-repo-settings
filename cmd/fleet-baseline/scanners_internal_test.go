//go:build unit

package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const fakeToolScript = `#!/bin/sh
{
  for a in "$@"; do printf 'arg=%s\n' "$a"; done
  printf 'pwd=%s\n' "$(pwd -P)"
  printf 'count=%s\n' "$GIT_CONFIG_COUNT"
  printf 'key0=%s\n' "$GIT_CONFIG_KEY_0"
  printf 'value0=%s\n' "$GIT_CONFIG_VALUE_0"
  printf 'key2=%s\n' "$GIT_CONFIG_KEY_2"
  printf 'value2=%s\n' "$GIT_CONFIG_VALUE_2"
} > "$FAKE_RECORD"
echo "tool output"
if [ "$FAKE_KILL" = 1 ]; then kill -9 $$; fi
exit "${FAKE_EXIT:-0}"
`

type fakeTool struct {
	record string
	vars   map[string]string
}

func installFakeTool(t *testing.T, name string, exitCode int) *fakeTool {
	t.Helper()
	bin := t.TempDir()
	script := filepath.Join(bin, name)
	if err := os.WriteFile(script, []byte(fakeToolScript), 0o600); err != nil {
		t.Fatalf("writing the fake %s: %v", name, err)
	}
	if err := os.Chmod(script, 0o700); err != nil { //nolint:gosec // WHY: the fake scanner must be executable
		t.Fatalf("making the fake %s executable: %v", name, err)
	}
	t.Setenv("PATH", bin)
	record := filepath.Join(t.TempDir(), "record")
	return &fakeTool{
		record: record,
		vars:   map[string]string{"FAKE_RECORD": record, "FAKE_EXIT": strconv.Itoa(exitCode)},
	}
}

func (f *fakeTool) recorded(t *testing.T) (args []string, fields map[string]string) {
	t.Helper()
	content, err := os.ReadFile(f.record)
	if err != nil {
		t.Fatalf("the tool did not run: %v", err)
	}
	fields = map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(content), "\n"), "\n") {
		key, value, _ := strings.Cut(line, "=")
		if key == "arg" {
			args = append(args, value)
			continue
		}
		fields[key] = value
	}
	return args, fields
}

func (f *fakeTool) ran() bool {
	_, err := os.Stat(f.record)
	return err == nil
}

func realPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolving %s: %v", path, err)
	}
	return resolved
}

func TestZizmorExitCodeMapping(t *testing.T) {
	tests := map[int]int{
		0:   exitAccepted,
		1:   exitError,
		2:   exitError,
		10:  exitError,
		11:  exitViolations,
		12:  exitViolations,
		13:  exitViolations,
		14:  exitViolations,
		15:  exitError,
		127: exitError,
		255: exitError,
	}
	for toolExit, want := range tests {
		t.Run(strconv.Itoa(toolExit), func(t *testing.T) {
			tool := installFakeTool(t, "zizmor", toolExit)
			root := t.TempDir()
			code, te := execute(t, tool.vars, "zizmor", "--dir", root)
			if code != want {
				t.Fatalf("zizmor exit %d mapped to %d, want %d (stderr %q)", toolExit, code, want, te.stderr)
			}
			if !strings.Contains(te.stdout.String(), "tool output") {
				t.Fatalf("the scanner's own output is not forwarded: %q", te.stdout)
			}
		})
	}
}

func TestZizmorMessages(t *testing.T) {
	tool := installFakeTool(t, "zizmor", 12)
	_, te := execute(t, tool.vars, "zizmor", "--dir", t.TempDir())
	if !strings.Contains(te.stderr.String(), "zizmor: findings reported (exit 12)") {
		t.Fatalf("stderr = %q", te.stderr)
	}
	tool = installFakeTool(t, "zizmor", 3)
	_, te = execute(t, tool.vars, "zizmor", "--dir", t.TempDir())
	if !strings.Contains(te.stderr.String(), "zizmor: failed (exit 3)") {
		t.Fatalf("stderr = %q", te.stderr)
	}
}

func TestZizmorArgumentsFollowTheToken(t *testing.T) {
	root := t.TempDir()
	tool := installFakeTool(t, "zizmor", 0)
	if code, _ := execute(t, tool.vars, "zizmor", "--dir", root); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	args, fields := tool.recorded(t)
	if want := []string{"--persona=auditor", "--format=github", "--offline", "."}; !slices.Equal(args, want) {
		t.Fatalf("without GH_TOKEN, zizmor ran with %v, want %v", args, want)
	}
	if fields["pwd"] != realPath(t, root) {
		t.Fatalf("zizmor ran in %q, want %q", fields["pwd"], realPath(t, root))
	}

	tool = installFakeTool(t, "zizmor", 0)
	tool.vars["GH_TOKEN"] = "token"
	if code, _ := execute(t, tool.vars, "zizmor", "--dir", root); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	args, _ = tool.recorded(t)
	if want := []string{"--persona=auditor", "--format=github", "."}; !slices.Equal(args, want) {
		t.Fatalf("with GH_TOKEN, zizmor ran with %v, want %v", args, want)
	}
}

func TestZizmorRunsInTheWorkingDirectoryByDefault(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	tool := installFakeTool(t, "zizmor", 0)
	if code, _ := execute(t, tool.vars, "zizmor"); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	_, fields := tool.recorded(t)
	if fields["pwd"] != realPath(t, root) {
		t.Fatalf("zizmor ran in %q, want %q", fields["pwd"], realPath(t, root))
	}
}

func TestScannerKilledBySignalIsAnError(t *testing.T) {
	for _, name := range []string{"zizmor", "gitleaks"} {
		t.Run(name, func(t *testing.T) {
			tool := installFakeTool(t, name, 0)
			tool.vars["FAKE_KILL"] = "1"
			tool.vars["GITHUB_EVENT_NAME"] = "workflow_dispatch"
			tool.vars["GITHUB_SHA"] = sha40
			tool.vars["GITHUB_EVENT_PATH"] = writeEvent(t, "{}")
			code, te := execute(t, tool.vars, name, "--dir", t.TempDir())
			if code != exitError || !strings.Contains(te.stderr.String(), "exit -1") {
				t.Fatalf("exit = %d, stderr %q", code, te.stderr)
			}
		})
	}
}

func TestScannerMissingFromPathIsAnError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	vars := map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_SHA": sha40, "GITHUB_EVENT_PATH": writeEvent(t, "{}")}
	for _, name := range []string{"zizmor", "gitleaks"} {
		code, te := execute(t, vars, name, "--dir", t.TempDir())
		if code != exitError || !strings.Contains(te.stderr.String(), "running "+name) {
			t.Fatalf("%s: exit = %d, stderr %q", name, code, te.stderr)
		}
	}
}

func TestScannerWithACancelledContextIsAnError(t *testing.T) {
	tool := installFakeTool(t, "zizmor", 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	te := newTestEnv(tool.vars)
	if code := runZizmor(ctx, []string{"--dir", t.TempDir()}, te.env); code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if tool.ran() {
		t.Fatal("the scanner started under a cancelled context")
	}
}

func TestGitleaksExitCodeMapping(t *testing.T) {
	tests := map[int]struct {
		code    int
		message string
	}{
		0:   {exitAccepted, ""},
		1:   {exitViolations, "gitleaks: leaks found"},
		2:   {exitError, "gitleaks: failed (exit 2)"},
		126: {exitError, "gitleaks: failed (exit 126)"},
		255: {exitError, "gitleaks: failed (exit 255)"},
	}
	for toolExit, want := range tests {
		t.Run(strconv.Itoa(toolExit), func(t *testing.T) {
			tool := installFakeTool(t, "gitleaks", toolExit)
			tool.vars["GITHUB_EVENT_NAME"] = "workflow_dispatch"
			tool.vars["GITHUB_SHA"] = sha40
			tool.vars["GITHUB_EVENT_PATH"] = writeEvent(t, "{}")
			code, te := execute(t, tool.vars, "gitleaks", "--dir", t.TempDir())
			if code != want.code {
				t.Fatalf("gitleaks exit %d mapped to %d, want %d (stderr %q)", toolExit, code, want.code, te.stderr)
			}
			if !strings.Contains(te.stderr.String(), want.message) {
				t.Fatalf("stderr = %q, want %q", te.stderr, want.message)
			}
		})
	}
}

func TestGitleaksScansTheRangeOfTheChange(t *testing.T) {
	tests := []struct {
		name        string
		vars        map[string]string
		payload     string
		wantRange   string
		wantWarning string
	}{
		{
			name:      "pull request",
			vars:      map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_REF": "master", "GITHUB_SHA": otherSHA},
			payload:   `{"pull_request":{"head":{"sha":"` + sha40 + `"}}}`,
			wantRange: "origin/master.." + sha40,
		},
		{
			name:      "push with a previous commit",
			vars:      map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_SHA": sha40},
			payload:   `{"before":"` + otherSHA + `"}`,
			wantRange: otherSHA + ".." + sha40,
		},
		{
			name:        "push of a new branch",
			vars:        map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_SHA": sha40},
			payload:     `{"before":"` + zeroSHA + `"}`,
			wantRange:   "-1 " + sha40,
			wantWarning: "::warning::No previous commit for this push; scanning " + sha40 + " alone.\n",
		},
		{
			name:      "manual run",
			vars:      map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_SHA": sha40},
			payload:   `{}`,
			wantRange: "-1 " + sha40,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := installFakeTool(t, "gitleaks", 0)
			vars := tool.vars
			maps.Copy(vars, tt.vars)
			vars["GITHUB_EVENT_PATH"] = writeEvent(t, tt.payload)
			root := t.TempDir()
			code, te := execute(t, vars, "gitleaks", "--dir", root)
			if code != exitAccepted {
				t.Fatalf("exit = %d (stderr %q)", code, te.stderr)
			}
			args, fields := tool.recorded(t)
			want := []string{"git", "--no-banner", "--redact", "--verbose", "--log-opts=" + tt.wantRange, "."}
			if !slices.Equal(args, want) {
				t.Fatalf("gitleaks ran with %q, want %q", args, want)
			}
			if fields["pwd"] != realPath(t, root) {
				t.Fatalf("gitleaks ran in %q, want %q", fields["pwd"], realPath(t, root))
			}
			wantOut := tt.wantWarning + "Scanning: git log " + tt.wantRange + "\ntool output\n"
			if te.stdout.String() != wantOut {
				t.Fatalf("stdout = %q, want %q", te.stdout, wantOut)
			}
		})
	}
}

func TestGitleaksDoesNotRunOnAnInvalidRange(t *testing.T) {
	tool := installFakeTool(t, "gitleaks", 0)
	tool.vars["GITHUB_EVENT_NAME"] = "pull_request"
	tool.vars["GITHUB_SHA"] = sha40
	tool.vars["GITHUB_BASE_REF"] = "-x"
	tool.vars["GITHUB_EVENT_PATH"] = writeEvent(t, "{}")
	code, te := execute(t, tool.vars, "gitleaks", "--dir", t.TempDir())
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if tool.ran() {
		t.Fatal("gitleaks ran although the base branch is not a usable ref")
	}
	if te.stdout.Len() != 0 {
		t.Fatalf("stdout = %q", te.stdout)
	}
}

func TestGitleaksFailsWhenItCannotAnnounceTheScan(t *testing.T) {
	tool := installFakeTool(t, "gitleaks", 0)
	tool.vars["GITHUB_EVENT_NAME"] = "workflow_dispatch"
	tool.vars["GITHUB_SHA"] = sha40
	tool.vars["GITHUB_EVENT_PATH"] = writeEvent(t, "{}")
	te := newTestEnv(tool.vars)
	te.env.stdout = refusingWriter{}
	if code := runGitleaks(t.Context(), []string{"--dir", t.TempDir()}, te.env); code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if tool.ran() {
		t.Fatal("gitleaks ran although its range could not be announced")
	}
}

func rangeEnv(t *testing.T, eventName, sha, base, payload string) *environment {
	t.Helper()
	vars := map[string]string{"GITHUB_EVENT_NAME": eventName, "GITHUB_SHA": sha, "GITHUB_BASE_REF": base}
	if payload != "" {
		vars["GITHUB_EVENT_PATH"] = writeEvent(t, payload)
	}
	return newTestEnv(vars).env
}

func prHead(sha string) string {
	return `{"pull_request":{"head":{"sha":"` + sha + `"}}}`
}

func pushBefore(sha string) string {
	return `{"before":"` + sha + `"}`
}

func TestChangeRange(t *testing.T) {
	sha256Hex := strings.Repeat("ab", 32)
	tests := []struct {
		name        string
		event       string
		sha         string
		base        string
		payload     string
		want        string
		wantWarning string
	}{
		{name: "pull request", event: "pull_request", sha: otherSHA, base: "master", payload: prHead(sha40), want: "origin/master.." + sha40},
		{
			name: "pull request with a slash in the base", event: "pull_request", sha: otherSHA, base: "release/1.0",
			payload: prHead(sha40), want: "origin/release/1.0.." + sha40,
		},
		{
			name: "pull request without a head in the payload falls back to GITHUB_SHA", event: "pull_request", sha: otherSHA,
			base: "master", payload: `{}`, want: "origin/master.." + otherSHA,
		},
		{
			name: "pull request with an empty head falls back to GITHUB_SHA", event: "pull_request", sha: otherSHA,
			base: "master", payload: prHead(""), want: "origin/master.." + otherSHA,
		},
		{
			name: "pull request head wins over the merge commit", event: "pull_request", sha: otherSHA,
			base: "master", payload: prHead(sha40), want: "origin/master.." + sha40,
		},
		{name: "push with a previous commit", event: "push", sha: sha40, payload: pushBefore(otherSHA), want: otherSHA + ".." + sha40},
		{
			name: "push with a sha-256 previous commit", event: "push", sha: sha256Hex,
			payload: pushBefore(sha256Hex), want: sha256Hex + ".." + sha256Hex,
		},
		{
			name: "push of a new branch", event: "push", sha: sha40, payload: pushBefore(zeroSHA),
			want: "-1 " + sha40, wantWarning: "No previous commit for this push; scanning " + sha40 + " alone.",
		},
		{
			name: "push without a previous commit", event: "push", sha: sha40, payload: `{}`,
			want: "-1 " + sha40, wantWarning: "No previous commit for this push; scanning " + sha40 + " alone.",
		},
		{name: "schedule", event: "schedule", sha: sha40, payload: `{}`, want: "-1 " + sha40},
		{name: "manual run", event: "workflow_dispatch", sha: sha40, payload: `{}`, want: "-1 " + sha40},
		{name: "other event names", event: "release", sha: sha40, payload: `{}`, want: "-1 " + sha40},
		{
			name: "pull_request_target is not a pull_request", event: "pull_request_target", sha: sha40,
			base: "master", payload: `{}`, want: "-1 " + sha40,
		},
		{
			name: "a previous commit on a manual run is ignored", event: "workflow_dispatch", sha: sha40,
			payload: pushBefore(otherSHA), want: "-1 " + sha40,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := changeRange(rangeEnv(t, tt.event, tt.sha, tt.base, tt.payload))
			if err != nil {
				t.Fatalf("changeRange: %v", err)
			}
			if got.logOpts != tt.want || got.warning != tt.wantWarning {
				t.Fatalf("changeRange = %q (warning %q), want %q (warning %q)", got.logOpts, got.warning, tt.want, tt.wantWarning)
			}
		})
	}
}

func TestChangeRangeRejectsWhatItCannotPassToGit(t *testing.T) {
	const pull, dispatch = "pull_request", "workflow_dispatch"
	badBase := func(name, base string) rejectCase {
		return rejectCase{name: name, event: pull, sha: sha40, base: base, payload: prHead(sha40), want: errInvalidRef}
	}
	badHead := func(name, sha string) rejectCase {
		return rejectCase{name: name, event: dispatch, sha: sha, payload: `{}`, want: errInvalidSHA}
	}
	badBefore := func(name, before string) rejectCase {
		return rejectCase{name: name, event: "push", sha: sha40, payload: pushBefore(before), want: errInvalidSHA}
	}
	tests := []rejectCase{
		{name: "no event name", event: "", sha: sha40, payload: `{}`, want: errEventNameUnset},
		{name: "no event path", event: "push", sha: sha40, payload: "", want: errEventPathUnset},
		{name: "pull request without a base", event: pull, sha: sha40, base: "", payload: prHead(sha40), want: errBaseRefUnset},
		badBase("base starting with a dash", "-x"),
		badBase("base that is an option", "--output=/etc/passwd"),
		badBase("base with a space", "a b"),
		badBase("base with a leading space", " a"),
		badBase("base with a tab", "a\tb"),
		badBase("base with a newline", "a\nb"),
		badBase("base with a carriage return", "a\rb"),
		badBase("base with a delete character", "a\x7fb"),
		badBase("base with a null byte", "a\x00b"),
		badHead("head unset", ""),
		badHead("head that is a ref name", "HEAD"),
		badHead("head that is an option", "--all"),
		badHead("head that is a count", "-1"),
		badHead("head in upper case", strings.ToUpper(sha40)),
		badHead("head one character short", sha40[:39]),
		badHead("head one character long", sha40+"0"),
		badHead("head between the two lengths", sha40+sha40[:10]),
		badHead("head with a trailing newline", sha40+"\n"),
		badHead("head with an appended option", sha40+" --all"),
		{name: "payload head that is not a sha", event: pull, sha: sha40, base: "master", payload: prHead("main"), want: errInvalidSHA},
		badBefore("previous commit that is not a sha", "main"),
		badBefore("previous commit that is an option", "--all"),
		badBefore("previous commit in upper case", strings.ToUpper(otherSHA)),
		badBefore("previous commit with a range inside", otherSHA+".."+sha40),
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := changeRange(rangeEnv(t, tt.event, tt.sha, tt.base, tt.payload))
			if !errors.Is(err, tt.want) {
				t.Fatalf("changeRange = %+v, %v, want %v", got, err, tt.want)
			}
			if got != nil {
				t.Fatalf("a range was returned with the error: %+v", got)
			}
		})
	}
}

type rejectCase struct {
	want    error
	name    string
	event   string
	sha     string
	base    string
	payload string
}

func TestChangeRangeReportsAnUnreadablePayload(t *testing.T) {
	env := newTestEnv(map[string]string{
		"GITHUB_EVENT_NAME": "push",
		"GITHUB_SHA":        sha40,
		"GITHUB_EVENT_PATH": filepath.Join(t.TempDir(), "gone.json"),
	}).env
	if _, err := changeRange(env); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want not-exist", err)
	}
	if _, err := changeRange(rangeEnv(t, "push", sha40, "", "{")); err == nil {
		t.Fatal("no error for a payload that is not JSON")
	}
}

func TestSafeDirectoryEnv(t *testing.T) {
	const root = "/work/space dir=x"
	appended := func(index int, existing ...string) []string {
		n := strconv.Itoa(index)
		return append(slices.Clone(existing),
			"GIT_CONFIG_KEY_"+n+"=safe.directory", "GIT_CONFIG_VALUE_"+n+"="+root, "GIT_CONFIG_COUNT="+strconv.Itoa(index+1))
	}
	tests := []struct {
		name    string
		environ []string
		want    []string
	}{
		{name: "no git configuration yet", environ: []string{"A=1"}, want: appended(0, "A=1")},
		{name: "an empty environment", environ: nil, want: appended(0)},
		{
			name: "two entries already set",
			environ: []string{
				"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=a.b", "GIT_CONFIG_VALUE_0=1", "GIT_CONFIG_KEY_1=c.d", "GIT_CONFIG_VALUE_1=2",
			},
			want: appended(2,
				"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=a.b", "GIT_CONFIG_VALUE_0=1", "GIT_CONFIG_KEY_1=c.d", "GIT_CONFIG_VALUE_1=2"),
		},
		{name: "a count of zero", environ: []string{"GIT_CONFIG_COUNT=0"}, want: appended(0, "GIT_CONFIG_COUNT=0")},
		{name: "a count that is not a number", environ: []string{"GIT_CONFIG_COUNT=many"}, want: appended(0, "GIT_CONFIG_COUNT=many")},
		{name: "a negative count", environ: []string{"GIT_CONFIG_COUNT=-4"}, want: appended(0, "GIT_CONFIG_COUNT=-4")},
		{
			name:    "the last of two counts wins, as it does for the child process",
			environ: []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_COUNT=3"},
			want:    appended(3, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_COUNT=3"),
		},
		{
			name:    "a similarly named variable is not the count",
			environ: []string{"MY_GIT_CONFIG_COUNT=5", "GIT_CONFIG_COUNTER=5"},
			want:    appended(0, "MY_GIT_CONFIG_COUNT=5", "GIT_CONFIG_COUNTER=5"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := safeDirectoryEnv(tt.environ, root); !slices.Equal(got, tt.want) {
				t.Fatalf("safeDirectoryEnv =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestSafeDirectoryEnvDoesNotWriteIntoTheCallersSlice(t *testing.T) {
	backing := []string{"A=1", "sentinel-1", "sentinel-2", "sentinel-3", "sentinel-4"}
	environ := backing[:1]
	_ = safeDirectoryEnv(environ, "/work")
	if !slices.Equal(backing[1:], []string{"sentinel-1", "sentinel-2", "sentinel-3", "sentinel-4"}) {
		t.Fatalf("the caller's backing array was overwritten: %q", backing)
	}
}

func TestToolSeesTheSafeDirectoryAppendedToItsConfiguration(t *testing.T) {
	root := t.TempDir()
	tool := installFakeTool(t, "zizmor", 0)
	tool.vars["GIT_CONFIG_COUNT"] = "2"
	if code, _ := execute(t, tool.vars, "zizmor", "--dir", root); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	_, fields := tool.recorded(t)
	if fields["count"] != "3" || fields["key2"] != "safe.directory" || fields["value2"] != root {
		t.Fatalf("the tool saw %v, want count 3 and safe.directory=%s at index 2", fields, root)
	}

	tool = installFakeTool(t, "zizmor", 0)
	if code, _ := execute(t, tool.vars, "zizmor", "--dir", root); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	_, fields = tool.recorded(t)
	if fields["count"] != "1" || fields["key0"] != "safe.directory" || fields["value0"] != root {
		t.Fatalf("the tool saw %v, want count 1 and safe.directory=%s at index 0", fields, root)
	}
}
