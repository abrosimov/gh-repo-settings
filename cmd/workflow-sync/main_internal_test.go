//go:build unit

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/workflowsync"
)

const (
	testToken = "s3cr3t-token-value"
	testOwner = "abrosimov"
)

type requestLog struct {
	t        *testing.T
	requests []string
	mu       sync.Mutex
}

func (l *requestLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	l.requests = append(l.requests, r.Method+" "+r.URL.Path)
	l.mu.Unlock()
	l.t.Errorf("unexpected request %s %s", r.Method, r.URL)
	w.WriteHeader(http.StatusTeapot)
}

func (l *requestLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

type harness struct {
	env    *environment
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	github *requestLog
}

func newHarness(t *testing.T, token string) *harness {
	t.Helper()
	github := &requestLog{t: t}
	server := httptest.NewServer(github)
	t.Cleanup(server.Close)
	h := &harness{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, github: github}
	h.env = &environment{
		stdout: h.stdout,
		stderr: h.stderr,
		getenv: func(key string) string {
			if key == "GITHUB_TOKEN" {
				return token
			}
			return ""
		},
		httpClient: server.Client(),
		backoff:    func(int) time.Duration { return 0 },
		endpoint:   server.URL,
	}
	return h
}

func (h *harness) run(args ...string) int {
	return run(context.Background(), args, h.env)
}

func writePolicy(t *testing.T, owner string, repositories map[string][3]string) string {
	t.Helper()
	listed := map[string]map[string]string{}
	for name, setting := range repositories {
		listed[name] = map[string]string{"stage": setting[0], "profile": setting[1], "runner": setting[2]}
	}
	content, err := json.Marshal(map[string]any{"owner": owner, "repositories": listed})
	if err != nil {
		t.Fatalf("encoding the policy: %v", err)
	}
	return writePolicyFile(t, string(content))
}

func writePolicyFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ci_policy.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing the policy: %v", err)
	}
	return path
}

func offSetting() [3]string { return [3]string{"off", "taskfile", "ubuntu-26.04"} }

func requireAborted(t *testing.T, h *harness, code int, contain string) {
	t.Helper()
	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", h.stdout)
	}
	stderr := h.stderr.String()
	if !strings.Contains(stderr, contain) {
		t.Errorf("stderr = %q, want it to contain %q", stderr, contain)
	}
	if strings.Contains(stderr, testToken) {
		t.Errorf("stderr = %q leaks the token", stderr)
	}
	if got := h.github.count(); got != 0 {
		t.Errorf("got %d requests, want none", got)
	}
}

func TestRunRejectsBadArgumentsWithExitTwoBeforeCallingGitHub(t *testing.T) {
	policy := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})
	cases := []struct {
		name    string
		args    []string
		contain string
	}{
		{"no arguments", nil, "--owner"},
		{"owner missing", []string{"--ci-policy", policy}, "--owner"},
		{"owner empty", []string{"--owner", "", "--ci-policy", policy}, "--owner"},
		{"owner blank", []string{"--owner", "  ", "--ci-policy", policy}, "--owner"},
		{"policy missing", []string{"--owner", testOwner}, "--ci-policy"},
		{"policy empty", []string{"--owner", testOwner, "--ci-policy", ""}, "--ci-policy"},
		{"stray argument", []string{"--owner", testOwner, "--ci-policy", policy, "extra"}, "Usage: workflow-sync"},
		{"stray argument before the flags", []string{"extra", "--owner", testOwner, "--ci-policy", policy}, "Usage: workflow-sync"},
		{"unknown flag", []string{"--owner", testOwner, "--ci-policy", policy, "--bogus"}, "Usage: workflow-sync"},
		{"owner flag without a value", []string{"--ci-policy", policy, "--owner"}, "Usage: workflow-sync"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testToken)

			code := h.run(tc.args...)

			requireAborted(t, h, code, tc.contain)
		})
	}
}

func TestRunHelpExitsZeroWithUsageOnStderr(t *testing.T) {
	for _, flag := range []string{"-h", "--help", "-help"} {
		t.Run(flag, func(t *testing.T) {
			h := newHarness(t, "")

			code := h.run(flag)

			if code != 0 || h.stdout.Len() != 0 {
				t.Errorf("exit code = %d, stdout = %q; want 0 and nothing on stdout", code, h.stdout)
			}
			stderr := h.stderr.String()
			for _, want := range []string{"Usage: workflow-sync --owner LOGIN --ci-policy FILE", "-owner", "-ci-policy", "fleet-baseline-sync"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr, want)
				}
			}
			if got := h.github.count(); got != 0 {
				t.Errorf("got %d requests, want none", got)
			}
		})
	}
}

func TestRunWithAnUnusablePolicyExitsTwoBeforeAnyRequest(t *testing.T) {
	cases := []struct {
		name    string
		policy  func(t *testing.T) string
		contain string
	}{
		{"a missing file", func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.json") }, "opening the CI policy"},
		{"an empty file", func(t *testing.T) string { return writePolicyFile(t, "") }, "malformed CI policy"},
		{"malformed JSON", func(t *testing.T) string { return writePolicyFile(t, `{"owner":`) }, "malformed CI policy"},
		{"a null document", func(t *testing.T) string { return writePolicyFile(t, `null`) }, "malformed CI policy"},
		{"missing repositories", func(t *testing.T) string { return writePolicyFile(t, `{"owner":"abrosimov"}`) }, "repositories is missing"},
		{"an unknown field", func(t *testing.T) string {
			return writePolicyFile(t, `{"owner":"abrosimov","repositories":{},"extra":true}`)
		}, "unknown field"},
		{"trailing data", func(t *testing.T) string {
			return writePolicyFile(t, `{"owner":"abrosimov","repositories":{}}]`)
		}, "data after the policy object"},
		{"another owner", func(t *testing.T) string {
			return writePolicy(t, "someone-else", map[string][3]string{"one": offSetting()})
		}, "the CI policy is for another owner"},
		{"an unknown profile", func(t *testing.T) string {
			return writePolicy(t, testOwner, map[string][3]string{"one": {"off", "gradle", "r"}})
		}, "unknown profile"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testToken)

			code := h.run("--owner", testOwner, "--ci-policy", tc.policy(t))

			requireAborted(t, h, code, "workflow-sync: ")
			if !strings.Contains(h.stderr.String(), tc.contain) {
				t.Errorf("stderr = %q, want it to contain %q", h.stderr, tc.contain)
			}
		})
	}
}

func TestRunNamesThePolicyFileOfAnotherOwner(t *testing.T) {
	h := newHarness(t, testToken)
	path := writePolicy(t, "someone-else", map[string][3]string{"one": offSetting()})

	code := h.run("--owner", testOwner, "--ci-policy", path)

	requireAborted(t, h, code, path)
	if !strings.Contains(h.stderr.String(), "someone-else") {
		t.Errorf("stderr = %q, want it to name the owner the policy is for", h.stderr)
	}
}

func TestRunTakesThePolicyOwnerIgnoringCase(t *testing.T) {
	h := newHarness(t, testToken)
	path := writePolicy(t, "ABROSIMOV", map[string][3]string{"one": offSetting()})

	code := h.run("--owner", "abrosimov", "--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
}

func TestRunWithAPlaceholderImageAboveTheOffStageExitsTwoNamingTheRepositoryBeforeAnyRequest(t *testing.T) {
	for _, stage := range []string{"synced", "gated", "strict"} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t, testToken)
			path := writePolicy(t, testOwner, map[string][3]string{"fine": offSetting(), "rolled-out": {stage, "taskfile", "my-runner"}})

			code := h.run("--owner", testOwner, "--ci-policy", path)

			requireAborted(t, h, code, "abrosimov/rolled-out")
			if stderr := h.stderr.String(); !strings.Contains(stderr, "placeholder") || strings.Contains(stderr, "abrosimov/fine") {
				t.Errorf("stderr = %q, want the placeholder image named for rolled-out only", stderr)
			}
		})
	}
}

func TestRunWithAnInvalidRunnerLabelAboveTheOffStageExitsTwoBeforeAnyRequest(t *testing.T) {
	h := newHarness(t, testToken)
	path := writePolicy(t, testOwner, map[string][3]string{"one": {"gated", "taskfile", "not a label!"}})

	code := h.run("--owner", testOwner, "--ci-policy", path)

	requireAborted(t, h, code, "runner label")
}

func TestRunWithoutATokenExitsTwoBeforeCallingGitHub(t *testing.T) {
	h := newHarness(t, "")
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	code := h.run("--owner", testOwner, "--ci-policy", path)

	requireAborted(t, h, code, "GITHUB_TOKEN is not set: export a token")
	if !strings.HasPrefix(h.stderr.String(), "workflow-sync: ") {
		t.Errorf("stderr = %q, want a workflow-sync message", h.stderr)
	}
}

func TestRunChecksThePolicyBeforeTheToken(t *testing.T) {
	h := newHarness(t, "")

	code := h.run("--owner", testOwner, "--ci-policy", filepath.Join(t.TempDir(), "absent.json"))

	requireAborted(t, h, code, "opening the CI policy")
	if strings.Contains(h.stderr.String(), "GITHUB_TOKEN") {
		t.Errorf("stderr = %q, want the policy error and not the token one", h.stderr)
	}
}

func TestRunWithEveryRepositoryOffSyncsNothingAndCountsThemOff(t *testing.T) {
	h := newHarness(t, testToken)
	path := writePolicy(t, testOwner, map[string][3]string{"alpha": offSetting(), "beta": offSetting(), "gamma": offSetting()})

	code := h.run("--owner", testOwner, "--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want no per-repository line for repositories at off", h.stdout)
	}
	if got, want := h.stderr.String(), "abrosimov: 0 in sync, 0 given a pull request, 0 skipped, 0 failed, 3 off\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	if got := h.github.count(); got != 0 {
		t.Errorf("got %d requests for repositories at off, want none", got)
	}
}

func TestRunWithNoRepositoriesInThePolicyExitsZero(t *testing.T) {
	h := newHarness(t, testToken)
	path := writePolicyFile(t, `{"owner":"abrosimov","repositories":{}}`)

	code := h.run("--owner", testOwner, "--ci-policy", path)

	if code != 0 || h.stderr.String() != "abrosimov: 0 in sync, 0 given a pull request, 0 skipped, 0 failed, 0 off\n" {
		t.Errorf("exit code = %d, stderr = %q; want 0 and an all-zero summary", code, h.stderr)
	}
}

func TestRunExitsTwoWhenTheSummaryCannotBeWritten(t *testing.T) {
	h := newHarness(t, testToken)
	h.env.stderr = refusingWriter{}
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	if code := h.run("--owner", testOwner, "--ci-policy", path); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
}

var errWriteRefused = errors.New("write refused")

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errWriteRefused }

func TestTallyCountsEachOutcomeAndTakesAnUnknownOneAsFailed(t *testing.T) {
	var counts tally

	for _, outcome := range []workflowsync.Outcome{
		workflowsync.OutcomeInSync, workflowsync.OutcomeInSync,
		workflowsync.OutcomeProposed,
		workflowsync.OutcomeSkipped, workflowsync.OutcomeSkipped, workflowsync.OutcomeSkipped,
		workflowsync.OutcomeFailed,
		workflowsync.Outcome("something new"), workflowsync.Outcome(""),
	} {
		counts.add(outcome)
	}

	want := tally{inSync: 2, proposed: 1, skipped: 3, failed: 3}
	if counts != want {
		t.Errorf("tally = %+v, want %+v", counts, want)
	}
}
