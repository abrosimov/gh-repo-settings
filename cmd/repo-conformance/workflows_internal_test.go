//go:build unit

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/fleet"
	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	baselineFile = ".github/workflows/baseline.yml"
	ciFile       = ".github/workflows/ci.yml"
	runnerLabel  = "my-runner"
	setupTask    = "abrosimov/.github/.github/actions/setup-task@0123456789abcdef0123456789abcdef01234567"

	baselineContent = "name: baseline\non: [push, pull_request]\njobs:\n  build:\n    runs-on: my-runner\n" +
		"    steps:\n      - uses: " + setupTask + "\n      - run: task build\n"
	ciContent = "name: ci\non: [push, pull_request]\njobs:\n  test:\n    runs-on: my-runner\n" +
		"    steps:\n      - uses: " + setupTask + "\n      - run: task test\n"

	dotGitHubSHA = "sha-dotgithub"
	workflowsSHA = "sha-workflows"
)

func treePath(repo, sha string) string { return repoPath(testOwner, repo) + "/git/trees/" + sha }

func blobPath(repo, name string) string {
	return repoPath(testOwner, repo) + "/git/blobs/sha-" + name
}

type checkedRepository struct {
	workflows map[string]string
	root      []string
}

func treeEntries(entries ...map[string]string) handler {
	return respondJSON(map[string]any{"tree": append([]map[string]string{}, entries...)})
}

func treeItem(name, kind, sha string) map[string]string {
	return map[string]string{"path": name, "type": kind, "sha": sha}
}

// snapshotRoutes serves what ReadWorkflows reads of a repository whose default branch is main.
func snapshotRoutes(repo string, checked checkedRepository) map[string]handler {
	rootEntries := make([]map[string]string, 0, len(checked.root)+1)
	for _, name := range checked.root {
		rootEntries = append(rootEntries, treeItem(name, "blob", "sha-"+name))
	}
	rootEntries = append(rootEntries, treeItem(".github", "tree", dotGitHubSHA))
	workflowEntries := make([]map[string]string, 0, len(checked.workflows))
	routes := map[string]handler{
		refPath(testOwner, repo):     respondJSON(map[string]any{"object": map[string]any{"sha": headSHA}}),
		treePath(repo, headSHA):      treeEntries(rootEntries...),
		treePath(repo, dotGitHubSHA): treeEntries(treeItem("workflows", "tree", workflowsSHA)),
	}
	for _, name := range slices.Sorted(maps.Keys(checked.workflows)) {
		workflowEntries = append(workflowEntries, treeItem(name, "blob", "sha-"+name))
		routes[blobPath(repo, name)] = respondJSON(map[string]any{
			"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(checked.workflows[name])),
		})
	}
	routes[treePath(repo, workflowsSHA)] = treeEntries(workflowEntries...)
	return routes
}

func (h *harness) countPrefix(prefix string) int {
	count := 0
	for _, r := range h.github.Requests() {
		if strings.HasPrefix(r.path, prefix) {
			count++
		}
	}
	return count
}

func conformingRepository() checkedRepository {
	return checkedRepository{
		root:      []string{"Taskfile.yml"},
		workflows: map[string]string{"baseline.yml": baselineContent, "ci.yml": ciContent},
	}
}

func withoutBaseline(checked checkedRepository) checkedRepository {
	workflows := maps.Clone(checked.workflows)
	delete(workflows, "baseline.yml")
	checked.workflows = workflows
	return checked
}

func with(checked checkedRepository, workflow, content string) checkedRepository {
	workflows := map[string]string{workflow: content}
	for name, existing := range checked.workflows {
		if name != workflow {
			workflows[name] = existing
		}
	}
	checked.workflows = workflows
	return checked
}

func withoutTaskfile(checked checkedRepository) checkedRepository {
	checked.root = nil
	return checked
}

func baselineOf(content string) *fleet.Workflow {
	sum := sha256.Sum256([]byte(content))
	return &fleet.Workflow{Content: []byte(content), SHA256: hex.EncodeToString(sum[:])}
}

func entryOf(name string, stage fleetpolicy.Stage) cipolicy.Entry {
	return cipolicy.Entry{
		Name:     name,
		Baseline: baselineOf(baselineContent),
		Setting:  cipolicy.Setting{Stage: stage, Profile: "taskfile", Runner: runnerLabel},
	}
}

func listed(name string) conformance.Repository {
	return conformance.Repository{Owner: testOwner, Name: name, DefaultBranch: "main", Licence: conformance.RequiredLicence}
}

// tail is the part of run after the repositories are listed.
func (h *harness) tail(t *testing.T, repositories []conformance.Repository, entries cipolicy.Entries) int {
	t.Helper()
	return h.tailWith(t, repositories, entries)
}

func (h *harness) tailWith(t *testing.T, repositories []conformance.Repository, entries cipolicy.Entries,
	options ...conformance.CheckerOption,
) int {
	t.Helper()
	client := conformance.NewGitHubClient(h.env.httpClient, h.env.endpoint, testToken, h.env.backoff)
	result := conformance.Check(repositories)
	belowStrict, err := checkWorkflows(context.Background(), client, repositories, entries, &result, options...)
	if err != nil {
		return fail(h.env.stderr, err)
	}
	return finishWithPolicy(h.env, testOwner, &result, belowStrict)
}

func (h *harness) withEnv(values map[string]string) {
	token := h.env.getenv("GITHUB_TOKEN")
	h.env.getenv = func(key string) string {
		if key == "GITHUB_TOKEN" {
			return token
		}
		return values[key]
	}
}

func writePolicy(t *testing.T, owner string, repositories map[string][3]string) string {
	t.Helper()
	listedRepositories := map[string]map[string]string{}
	for name, setting := range repositories {
		listedRepositories[name] = map[string]string{"stage": setting[0], "profile": setting[1], "runner": setting[2]}
	}
	content, err := json.Marshal(map[string]any{"owner": owner, "repositories": listedRepositories})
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

func requireNoRequests(t *testing.T, h *harness) {
	t.Helper()
	if requests := h.github.Requests(); len(requests) != 0 {
		t.Errorf("got %d requests, want none: %v", len(requests), requests)
	}
}

func TestRunWithAnUnusablePolicyExitsTwoBeforeAnyRequest(t *testing.T) {
	cases := []struct {
		name    string
		policy  func(t *testing.T) string
		contain string
	}{
		{"a missing file", func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.json") }, "opening the CI policy"},
		{"a directory", func(t *testing.T) string { return t.TempDir() }, "reading the CI policy"},
		{"an empty file", func(t *testing.T) string { return writePolicyFile(t, "") }, "malformed CI policy"},
		{"malformed JSON", func(t *testing.T) string { return writePolicyFile(t, `{"owner":`) }, "malformed CI policy"},
		{"a null document", func(t *testing.T) string { return writePolicyFile(t, `null`) }, "malformed CI policy"},
		{"an unknown field", func(t *testing.T) string {
			return writePolicyFile(t, `{"owner":"abrosimov","repositories":{},"extra":1}`)
		}, "unknown field"},
		{"trailing data", func(t *testing.T) string {
			return writePolicyFile(t, `{"owner":"abrosimov","repositories":{}}{"owner":"x"}`)
		}, "data after the policy object"},
		{"another owner", func(t *testing.T) string {
			return writePolicy(t, "someone-else", map[string][3]string{"one": offSetting()})
		}, "the CI policy is for another owner"},
		{"an unknown stage", func(t *testing.T) string {
			return writePolicy(t, testOwner, map[string][3]string{"one": {"always", "taskfile", "r"}})
		}, "unknown stage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testToken, nil)
			path := tc.policy(t)

			code := h.run("--ci-policy", path)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if h.stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", h.stdout)
			}
			stderr := h.stderr.String()
			if !strings.HasPrefix(stderr, "repo-conformance: ") || !strings.Contains(stderr, tc.contain) {
				t.Errorf("stderr = %q, want a repo-conformance message containing %q", stderr, tc.contain)
			}
			requireNoRequests(t, h)
		})
	}
}

func TestRunNamesThePolicyFileOfAnotherOwner(t *testing.T) {
	h := newHarness(t, testToken, nil)
	path := writePolicy(t, "someone-else", map[string][3]string{"one": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 2 || !strings.Contains(h.stderr.String(), path) || !strings.Contains(h.stderr.String(), "someone-else") {
		t.Errorf("exit code = %d, stderr = %q; want 2 naming the file and the owner it is for", code, h.stderr)
	}
}

func TestRunComparesThePolicyOwnerAgainstTheOwnerFlagIgnoringCase(t *testing.T) {
	routes := organisationRoutes("Someone", repoJSON{name: "one", licence: "Apache-2.0"})
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, "someone", map[string][3]string{"one": offSetting()})

	code := h.run("--owner", "Someone", "--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
}

func TestRunWithAPlaceholderImageAboveTheOffStageExitsTwoNamingTheRepositoryBeforeAnyRequest(t *testing.T) {
	for _, stage := range []string{"synced", "gated", "strict"} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t, testToken, nil)
			path := writePolicy(t, testOwner, map[string][3]string{"fine": offSetting(), "rolled-out": {stage, "taskfile", "my-runner"}})

			code := h.run("--ci-policy", path)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			stderr := h.stderr.String()
			if !strings.Contains(stderr, "abrosimov/rolled-out") || !strings.Contains(stderr, "placeholder") {
				t.Errorf("stderr = %q, want it to name abrosimov/rolled-out and the placeholder image", stderr)
			}
			if strings.Contains(stderr, "abrosimov/fine") {
				t.Errorf("stderr = %q, want it not to name the repository at the off stage", stderr)
			}
			if h.stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", h.stdout)
			}
			requireNoRequests(t, h)
		})
	}
}

func TestRunWithAnEmptyPolicyPathIsNotTheSameAsRunningWithoutAPolicy(t *testing.T) {
	routes := organisationRoutes(testOwner, repoJSON{name: "one", licence: "Apache-2.0"})
	h := newHarness(t, testToken, routes)

	code := h.run("--ci-policy=")

	if code != 2 {
		t.Errorf("exit code = %d, want 2: a policy flag with no file must not silently skip the workflow checks", code)
	}
	if strings.Contains(h.stderr.String(), "repositories checked") {
		t.Errorf("stderr = %q, want no conformance summary from a run that checked no workflows", h.stderr)
	}
}

func TestRunWithAPolicyButNoTokenExitsTwoBeforeCallingGitHub(t *testing.T) {
	h := newHarness(t, "", nil)
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 2 || !strings.Contains(h.stderr.String(), "GITHUB_TOKEN") {
		t.Errorf("exit code = %d, stderr = %q; want 2 naming GITHUB_TOKEN", code, h.stderr)
	}
	requireNoRequests(t, h)
}

func TestRunWithEveryRepositoryOffReadsNoWorkflowAndListsEachCheckedRepositoryBelowStrict(t *testing.T) {
	routes := organisationRoutes(testOwner,
		repoJSON{name: "beta", licence: "Apache-2.0"},
		repoJSON{name: "alpha", licence: "Apache-2.0"},
	)
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, testOwner, map[string][3]string{"alpha": offSetting(), "beta": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	wantStdout := "below strict: abrosimov/alpha: stage off\nbelow strict: abrosimov/beta: stage off\n"
	if got := h.stdout.String(); got != wantStdout {
		t.Errorf("stdout = %q, want %q", got, wantStdout)
	}
	if got, want := h.stderr.String(), "abrosimov: 2 repositories checked, 0 violation(s), 0 failing, 2 below strict\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	for _, name := range []string{"alpha", "beta"} {
		for _, path := range []string{treePath(name, headSHA), blobPath(name, "ci.yml")} {
			if got := h.github.Count(path); got != 0 {
				t.Errorf("%s requested %d times, want 0", path, got)
			}
		}
		if got := h.github.Count(refPath(testOwner, name)); got != 1 {
			t.Errorf("the head of %s was read %d times, want 1 (by the gate only)", name, got)
		}
	}
}

func TestRunWithEveryRepositoryOffLeavesTheExitCodeToTheExistingRules(t *testing.T) {
	routes := organisationRoutes(testOwner,
		repoJSON{name: "licensed", licence: "Apache-2.0"},
		repoJSON{name: "unlicensed", licence: "MIT", root: []string{"CONTRIBUTING.md"}},
	)
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, testOwner, map[string][3]string{"licensed": offSetting(), "unlicensed": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 1 {
		t.Errorf("exit code = %d, want 1; stderr: %s", code, h.stderr)
	}
	want := "abrosimov/unlicensed: licence: MIT detected, Apache-2.0 required\n" +
		"abrosimov/unlicensed: community health override: CONTRIBUTING.md\n" +
		"below strict: abrosimov/licensed: stage off\n" +
		"below strict: abrosimov/unlicensed: stage off\n"
	if got := h.stdout.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := h.stderr.String(), "abrosimov: 2 repositories checked, 2 violation(s), 2 failing, 2 below strict\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunWithAPolicyKeepsTheRulesOfTheRunWithoutOneForTheSameRepositories(t *testing.T) {
	build := func() *harness {
		return newHarness(t, testToken, organisationRoutes(testOwner,
			repoJSON{name: "one", licence: "MIT", root: []string{"SECURITY.md"}, jobs: []string{"lint"}}))
	}
	without := build()
	with := build()
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	codeWithout := without.run()
	codeWith := with.run("--ci-policy", path)

	if codeWithout != 1 || codeWith != 1 {
		t.Fatalf("exit codes = %d without, %d with the policy; want 1 and 1", codeWithout, codeWith)
	}
	if got, want := with.stdout.String(), without.stdout.String()+"below strict: abrosimov/one: stage off\n"; got != want {
		t.Errorf("stdout with the policy = %q, want the violations of the run without it, then %q", got, "below strict")
	}
}

func TestRunWithoutAPolicyMakesTheSameRequestsAndWritesNoSummary(t *testing.T) {
	summary := filepath.Join(t.TempDir(), "summary.md")
	routes := organisationRoutes(testOwner, repoJSON{name: "one", licence: "Apache-2.0"})
	h := newHarness(t, testToken, routes)
	h.withEnv(map[string]string{"GITHUB_STEP_SUMMARY": summary})

	code := h.run()

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	if got, want := h.stderr.String(), "abrosimov: 1 repositories checked, 0 violation(s)\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	if got := len(h.github.Requests()); got != 7 {
		t.Errorf("got %d requests, want 7", got)
	}
	if _, err := os.Stat(summary); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the step summary was written without a policy: %v", err)
	}
}

func TestRunListsARepositoryAbsentFromThePolicyAsOffAndReadsNoWorkflowOfIt(t *testing.T) {
	routes := organisationRoutes(testOwner,
		repoJSON{name: "declared", licence: "Apache-2.0"},
		repoJSON{name: "stranger", licence: "Apache-2.0"},
	)
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, testOwner, map[string][3]string{"declared": offSetting(), "gone-from-github": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	want := "below strict: abrosimov/declared: stage off\nbelow strict: abrosimov/stranger: stage off (not in the CI policy)\n"
	if got := h.stdout.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := h.stderr.String(), "abrosimov: 2 repositories checked, 0 violation(s), 0 failing, 2 below strict\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	if got := h.github.Count(treePath("stranger", headSHA)); got != 0 {
		t.Errorf("a workflow tree of the repository outside the policy was read %d times, want 0", got)
	}
}

func TestRunFindsTheRepositoryInThePolicyIgnoringCase(t *testing.T) {
	routes := organisationRoutes(testOwner, repoJSON{name: "mixed-case", licence: "Apache-2.0"})
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, testOwner, map[string][3]string{"Mixed-CASE": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	if got, want := h.stdout.String(), "below strict: abrosimov/mixed-case: stage off\n"; got != want {
		t.Errorf("stdout = %q, want %q: the policy entry applies whatever the case of the name", got, want)
	}
}

func TestRunListsNeitherForksNorArchivedNorEmptyRepositoriesAndReadsNothingOfThem(t *testing.T) {
	routes := organisationRoutes(testOwner,
		repoJSON{name: "forked", licence: "MIT", fork: true},
		repoJSON{name: "old", licence: "MIT", archived: true},
		repoJSON{name: "blank", licence: "MIT"},
		repoJSON{name: "live", licence: "Apache-2.0"},
	)
	routes[rootTreePath(testOwner, "blank")] = respondWith(http.StatusConflict, `{"message":"Git Repository is empty."}`)
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, testOwner, map[string][3]string{
		"forked": offSetting(), "old": offSetting(), "blank": offSetting(), "live": offSetting(),
	})

	code := h.run("--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	if got, want := h.stdout.String(), "below strict: abrosimov/live: stage off\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := h.stderr.String(), "abrosimov: 1 repositories checked, 0 violation(s), 0 failing, 1 below strict\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	for _, name := range []string{"forked", "old", "blank"} {
		if got := h.github.Count(treePath(name, headSHA)); got != 0 {
			t.Errorf("the workflow tree of %s was read %d times, want 0", name, got)
		}
	}
}

func TestRunAppliesThePolicyAlongsideOnlyGate(t *testing.T) {
	routes := organisationRoutes(testOwner, repoJSON{name: "one", licence: "MIT", root: []string{"CONTRIBUTING.md"}})
	h := newHarness(t, testToken, routes)
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	code := h.run("--only-gate", "--ci-policy", path)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stdout: %s stderr: %s", code, h.stdout, h.stderr)
	}
	if got, want := h.stdout.String(), "below strict: abrosimov/one: stage off\n"; got != want {
		t.Errorf("stdout = %q, want %q: the gate-only run still lists the repositories below strict", got, want)
	}
	if got, want := h.stderr.String(), "abrosimov: 1 repositories checked, 0 violation(s), 0 failing, 1 below strict\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunWritesTheRepositoriesBelowStrictToTheStepSummary(t *testing.T) {
	summary := filepath.Join(t.TempDir(), "summary.md")
	if err := os.WriteFile(summary, []byte("earlier step\n"), 0o600); err != nil {
		t.Fatalf("seeding the summary: %v", err)
	}
	routes := organisationRoutes(testOwner,
		repoJSON{name: "beta", licence: "Apache-2.0"},
		repoJSON{name: "alpha", licence: "Apache-2.0"},
		repoJSON{name: "stranger", licence: "Apache-2.0"},
	)
	h := newHarness(t, testToken, routes)
	h.withEnv(map[string]string{"GITHUB_STEP_SUMMARY": summary})
	path := writePolicy(t, testOwner, map[string][3]string{"alpha": offSetting(), "beta": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	content, err := os.ReadFile(summary)
	if err != nil {
		t.Fatalf("reading the summary: %v", err)
	}
	want := "earlier step\n" +
		"### Fleet CI policy of abrosimov: repositories below strict\n\n" +
		"| Repository | Stage |\n|---|---|\n" +
		"| abrosimov/alpha | off |\n| abrosimov/beta | off |\n| abrosimov/stranger | off (not in the CI policy) |\n"
	if string(content) != want {
		t.Errorf("summary = %q, want %q", content, want)
	}
}

func TestPrintBelowStrictSaysEveryRepositoryIsStrictWhenNoneIsBelow(t *testing.T) {
	summary := filepath.Join(t.TempDir(), "summary.md")
	h := newHarness(t, testToken, nil)
	h.withEnv(map[string]string{"GITHUB_STEP_SUMMARY": summary})

	err := printBelowStrict(h.env, testOwner, nil)

	if err != nil {
		t.Fatalf("printBelowStrict: %v", err)
	}
	content, readErr := os.ReadFile(summary)
	if readErr != nil {
		t.Fatalf("reading the summary: %v", readErr)
	}
	want := "### Fleet CI policy of abrosimov: repositories below strict\n\nEvery checked repository is at the strict stage.\n"
	if string(content) != want {
		t.Errorf("summary = %q, want %q", content, want)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing when no repository is below strict", h.stdout)
	}
}

func TestPrintBelowStrictWritesNoSummaryWithoutTheEnvironmentVariable(t *testing.T) {
	h := newHarness(t, testToken, nil)

	err := printBelowStrict(h.env, testOwner, []stageRow{{repository: "abrosimov/one", stage: "synced"}})

	if err != nil || h.stdout.String() != "below strict: abrosimov/one: stage synced\n" {
		t.Errorf("printBelowStrict = %v, stdout %q; want the line and no error", err, h.stdout)
	}
}

func TestRunExitsTwoWhenTheStepSummaryCannotBeWritten(t *testing.T) {
	routes := organisationRoutes(testOwner, repoJSON{name: "one", licence: "Apache-2.0"})
	h := newHarness(t, testToken, routes)
	h.withEnv(map[string]string{"GITHUB_STEP_SUMMARY": filepath.Join(t.TempDir(), "no-such-directory", "summary.md")})
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 2 || !strings.Contains(h.stderr.String(), "step summary") {
		t.Errorf("exit code = %d, stderr = %q; want 2 naming the step summary", code, h.stderr)
	}
}

func TestRunExitsTwoWhenTheRepositoriesBelowStrictCannotBeWritten(t *testing.T) {
	routes := organisationRoutes(testOwner, repoJSON{name: "one", licence: "Apache-2.0"})
	h := newHarness(t, testToken, routes)
	h.env.stdout = refusingWriter{}
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 2 || !strings.Contains(h.stderr.String(), "writing the repositories below strict") {
		t.Errorf("exit code = %d, stderr = %q; want 2 reporting the failed write", code, h.stderr)
	}
}

func TestRunHelpListsTheCIPolicyFlag(t *testing.T) {
	h := newHarness(t, "", nil)

	code := h.run("--help")

	if code != 0 || !strings.Contains(h.stderr.String(), "-ci-policy") || !strings.Contains(h.stderr.String(), "[--ci-policy FILE]") {
		t.Errorf("exit code = %d, stderr = %q; want 0 and usage listing -ci-policy", code, h.stderr)
	}
}

func TestCheckedRepositoriesAboveOffAreReadAtTheHeadAndReportedByStage(t *testing.T) {
	tests := []struct {
		name       string
		stage      fleetpolicy.Stage
		repository checkedRepository
		code       int
		violations []string
		stderr     string
		below      []string
	}{
		{
			name: "synced with baseline.yml missing is reported", stage: fleetpolicy.StageSynced,
			repository: withoutBaseline(conformingRepository()), code: 0,
			violations: []string{"abrosimov/one: workflow policy: reported at stage synced: universal rule baseline: " + baselineFile + ": missing"},
			stderr:     "abrosimov: 1 repositories checked, 1 violation(s), 0 failing, 1 below strict\n",
			below:      []string{"below strict: abrosimov/one: stage synced"},
		},
		{
			name: "gated with baseline.yml missing fails", stage: fleetpolicy.StageGated,
			repository: withoutBaseline(conformingRepository()), code: 1,
			violations: []string{"abrosimov/one: workflow policy: fails at stage gated: universal rule baseline: " + baselineFile + ": missing"},
			stderr:     "abrosimov: 1 repositories checked, 1 violation(s), 1 failing, 1 below strict\n",
			below:      []string{"below strict: abrosimov/one: stage gated"},
		},
		{
			name: "gated with no Taskfile is reported", stage: fleetpolicy.StageGated,
			repository: withoutTaskfile(conformingRepository()), code: 0,
			violations: []string{"abrosimov/one: workflow policy: reported at stage gated: toolchain rule taskfile: repository: no Taskfile"},
			stderr:     "abrosimov: 1 repositories checked, 1 violation(s), 0 failing, 1 below strict\n",
			below:      []string{"below strict: abrosimov/one: stage gated"},
		},
		{
			name: "strict with no Taskfile fails", stage: fleetpolicy.StageStrict,
			repository: withoutTaskfile(conformingRepository()), code: 1,
			violations: []string{"abrosimov/one: workflow policy: fails at stage strict: toolchain rule taskfile: repository: no Taskfile"},
			stderr:     "abrosimov: 1 repositories checked, 1 violation(s), 1 failing, 0 below strict\n",
		},
		{
			name: "a conforming strict repository has nothing to report", stage: fleetpolicy.StageStrict,
			repository: conformingRepository(), code: 0,
			stderr: "abrosimov: 1 repositories checked, 0 violation(s), 0 failing, 0 below strict\n",
		},
		{
			name: "baseline.yml equal to the rendering has no baseline violation", stage: fleetpolicy.StageStrict,
			repository: with(conformingRepository(), "baseline.yml", baselineContent), code: 0,
			stderr: "abrosimov: 1 repositories checked, 0 violation(s), 0 failing, 0 below strict\n",
		},
		{
			name: "baseline.yml one byte different differs", stage: fleetpolicy.StageGated,
			repository: with(conformingRepository(), "baseline.yml", baselineContent+"\n"), code: 1,
			violations: []string{
				"abrosimov/one: workflow policy: fails at stage gated: universal rule baseline: " + baselineFile + ": differs from the rendering",
			},
			stderr: "abrosimov: 1 repositories checked, 1 violation(s), 1 failing, 1 below strict\n",
			below:  []string{"below strict: abrosimov/one: stage gated"},
		},
		{
			name: "a workflow that is not YAML is a violation and not an error", stage: fleetpolicy.StageSynced,
			repository: with(conformingRepository(), "broken.yml", "name: [unclosed\n"), code: 0,
			violations: []string{
				"abrosimov/one: workflow policy: reported at stage synced: universal rule workflow-syntax: .github/workflows/broken.yml: ",
				"abrosimov/one: workflow policy: reported at stage synced: universal rule actionlint: .github/workflows/broken.yml:1: ",
			},
			stderr: "abrosimov: 1 repositories checked, 2 violation(s), 0 failing, 1 below strict\n",
			below:  []string{"below strict: abrosimov/one: stage synced"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testToken, snapshotRoutes("one", tc.repository))

			code := h.tail(t, []conformance.Repository{listed("one")}, cipolicy.Entries{entryOf("one", tc.stage)})

			if code != tc.code {
				t.Errorf("exit code = %d, want %d; stdout: %s stderr: %s", code, tc.code, h.stdout, h.stderr)
			}
			lines := strings.Split(strings.TrimSuffix(h.stdout.String(), "\n"), "\n")
			if h.stdout.Len() == 0 {
				lines = nil
			}
			if len(lines) != len(tc.violations)+len(tc.below) {
				t.Fatalf("stdout = %q, want %d violation line(s) and %d below-strict line(s)", h.stdout, len(tc.violations), len(tc.below))
			}
			for i, want := range tc.violations {
				if !strings.HasPrefix(lines[i], want) {
					t.Errorf("line %d = %q, want it to start with %q", i, lines[i], want)
				}
			}
			for i, want := range tc.below {
				if got := lines[len(tc.violations)+i]; got != want {
					t.Errorf("line %d = %q, want %q", len(tc.violations)+i, got, want)
				}
			}
			if got := h.stderr.String(); got != tc.stderr {
				t.Errorf("stderr = %q, want %q", got, tc.stderr)
			}
		})
	}
}

func TestCheckedRepositoryWithMissingBaselineNamesTheRenderedChecksum(t *testing.T) {
	h := newHarness(t, testToken, snapshotRoutes("one", withoutBaseline(conformingRepository())))

	h.tail(t, []conformance.Repository{listed("one")}, cipolicy.Entries{entryOf("one", fleetpolicy.StageSynced)})

	if want := "sha256 " + baselineOf(baselineContent).SHA256; !strings.Contains(h.stdout.String(), want) {
		t.Errorf("stdout = %q, want it to contain %q", h.stdout, want)
	}
}

func TestCheckWorkflowsReadsOnlyTheRepositoriesAboveOffAndOnlyAtTheirHead(t *testing.T) {
	routes := snapshotRoutes("strict-one", conformingRepository())
	maps.Copy(routes, snapshotRoutes("synced-one", conformingRepository()))
	h := newHarness(t, testToken, routes)
	repositories := []conformance.Repository{listed("off-one"), listed("strict-one"), listed("synced-one"), listed("undeclared")}
	entries := cipolicy.Entries{
		entryOf("off-one", fleetpolicy.StageOff), entryOf("strict-one", fleetpolicy.StageStrict), entryOf("synced-one", fleetpolicy.StageSynced),
	}

	code := h.tail(t, repositories, entries)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	for _, name := range []string{"off-one", "undeclared"} {
		if requests := h.countPrefix(repoPath(testOwner, name) + "/"); requests != 0 {
			t.Errorf("%d requests for %s, want none", requests, name)
		}
	}
	for _, name := range []string{"strict-one", "synced-one"} {
		if got := h.github.Count(treePath(name, headSHA)); got != 1 {
			t.Errorf("the head tree of %s was read %d times, want 1", name, got)
		}
		if got := h.github.Count(treePath(name, "main")); got != 0 {
			t.Errorf("the tree of %s was read by branch name %d times, want 0", name, got)
		}
	}
	wantBelow := "below strict: abrosimov/off-one: stage off\n" +
		"below strict: abrosimov/synced-one: stage synced\n" +
		"below strict: abrosimov/undeclared: stage off (not in the CI policy)\n"
	if got := h.stdout.String(); got != wantBelow {
		t.Errorf("stdout = %q, want %q", got, wantBelow)
	}
}

func TestCheckWorkflowsLooksTheRepositoryUpIgnoringCase(t *testing.T) {
	h := newHarness(t, testToken, snapshotRoutes("Mixed", withoutBaseline(conformingRepository())))

	code := h.tail(t, []conformance.Repository{listed("Mixed")}, cipolicy.Entries{entryOf("mixed", fleetpolicy.StageGated)})

	if code != 1 || !strings.Contains(h.stdout.String(), "fails at stage gated") {
		t.Errorf("exit code = %d, stdout = %q; want the entry of mixed to apply to Mixed", code, h.stdout)
	}
	if strings.Contains(h.stdout.String(), "not in the CI policy") {
		t.Errorf("stdout = %q, want the repository found in the policy", h.stdout)
	}
}

func TestCheckWorkflowsSortsViolationsByRepositoryAcrossTheGateAndTheWorkflowRules(t *testing.T) {
	routes := snapshotRoutes("a-flawed", withoutBaseline(conformingRepository()))
	h := newHarness(t, testToken, routes)
	flawedLicence := listed("b-licence")
	flawedLicence.Licence = "MIT"
	repositories := []conformance.Repository{flawedLicence, listed("a-flawed")}
	entries := cipolicy.Entries{entryOf("a-flawed", fleetpolicy.StageSynced), entryOf("b-licence", fleetpolicy.StageOff)}

	h.tail(t, repositories, entries)

	lines := strings.Split(h.stdout.String(), "\n")
	if len(lines) < 2 {
		t.Fatalf("stdout = %q, want two violations", h.stdout)
	}
	if !strings.HasPrefix(lines[0], "abrosimov/a-flawed: workflow policy:") || !strings.HasPrefix(lines[1], "abrosimov/b-licence: licence:") {
		t.Errorf("stdout = %q, want the violations ordered by repository", h.stdout)
	}
}

func TestCheckWorkflowsNamesThePermissionARefusedReadNeeds(t *testing.T) {
	targets := []struct {
		name    string
		path    string
		contain string
	}{
		{"head tree", treePath("one", headSHA), "read access to contents"},
		{".github tree", treePath("one", dotGitHubSHA), "read access to contents"},
		{"workflows tree", treePath("one", workflowsSHA), "read access to contents"},
		{"workflow blob", blobPath("one", "ci.yml"), "(Contents: read)"},
		{"baseline blob", blobPath("one", "baseline.yml"), "(Contents: read)"},
		{"head ref", refPath(testOwner, "one"), "(Contents: read)"},
	}
	for _, target := range targets {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(target.name+" "+strconv.Itoa(status), func(t *testing.T) {
				routes := snapshotRoutes("one", conformingRepository())
				routes[target.path] = respondWith(status, `{"message":"Resource not accessible"}`)
				h := newHarness(t, testToken, routes)

				code := h.tail(t, []conformance.Repository{listed("one")}, cipolicy.Entries{entryOf("one", fleetpolicy.StageStrict)})

				if code != 2 {
					t.Errorf("exit code = %d, want 2", code)
				}
				if stderr := h.stderr.String(); !strings.HasPrefix(stderr, "repo-conformance: ") || !strings.Contains(stderr, target.contain) {
					t.Errorf("stderr = %q, want a repo-conformance message containing %q", stderr, target.contain)
				}
				if h.stdout.Len() != 0 {
					t.Errorf("stdout = %q, want nothing printed before the failure", h.stdout)
				}
			})
		}
	}
}

func TestCheckWorkflowsReturnsTheErrorOfTheReadThatFailed(t *testing.T) {
	routes := snapshotRoutes("one", conformingRepository())
	routes[blobPath("one", "ci.yml")] = respondWith(http.StatusForbidden, `{"message":"no"}`)
	h := newHarness(t, testToken, routes)
	client := conformance.NewGitHubClient(h.env.httpClient, h.env.endpoint, testToken, h.env.backoff)
	var result conformance.Result

	belowStrict, err := checkWorkflows(t.Context(), client, []conformance.Repository{listed("one")},
		cipolicy.Entries{entryOf("one", fleetpolicy.StageStrict)}, &result)

	if !errors.Is(err, github.ErrPermission) || belowStrict != nil {
		t.Errorf("checkWorkflows = %v, %v; want ErrPermission and no rows", belowStrict, err)
	}
}

func TestRunExitsTwoWhenTheViolationsOfAPolicyRunCannotBeWritten(t *testing.T) {
	h := newHarness(t, testToken, organisationRoutes(testOwner, repoJSON{name: "mit", licence: "MIT"}))
	h.env.stdout = refusingWriter{}
	path := writePolicy(t, testOwner, map[string][3]string{"mit": offSetting()})

	code := h.run("--ci-policy", path)

	if code != 2 || !strings.Contains(h.stderr.String(), "writing violations") {
		t.Errorf("exit code = %d, stderr = %q; want 2 reporting the failed write", code, h.stderr)
	}
}

func TestRunExitsTwoWhenTheSummaryLineOfAPolicyRunCannotBeWritten(t *testing.T) {
	h := newHarness(t, testToken, organisationRoutes(testOwner, repoJSON{name: "one", licence: "Apache-2.0"}))
	h.env.stderr = refusingWriter{}
	path := writePolicy(t, testOwner, map[string][3]string{"one": offSetting()})

	if code := h.run("--ci-policy", path); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
}

func TestRunWithAnEmptyPolicyPathFailsOnItsOwnCauseBeforeTheTokenAndAnyRequest(t *testing.T) {
	for _, args := range [][]string{{"--ci-policy="}, {"--ci-policy", ""}, {"--ci-policy=", "--report-baseline-drift"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t, "", nil)

			code := h.run(args...)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if stderr := h.stderr.String(); !strings.Contains(stderr, "--ci-policy names no file") || strings.Contains(stderr, "GITHUB_TOKEN") {
				t.Errorf("stderr = %q, want the empty policy named and the token not blamed", stderr)
			}
			if h.stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", h.stdout)
			}
			requireNoRequests(t, h)
		})
	}
}

func TestParseFlagsReadsTheReportBaselineDriftFlag(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantDrift bool
		wantPath  string
	}{
		{"absent", []string{"--ci-policy", "p.json"}, false, "p.json"},
		{"present", []string{"--ci-policy", "p.json", "--report-baseline-drift"}, true, "p.json"},
		{"present before the policy", []string{"--report-baseline-drift", "--ci-policy=p.json"}, true, "p.json"},
		{"present without a policy", []string{"--report-baseline-drift"}, true, ""},
		{"explicitly false", []string{"--ci-policy", "p.json", "--report-baseline-drift=false"}, false, "p.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stderr := &bytes.Buffer{}

			opts, code := parseFlags(tt.args, stderr)

			if opts == nil || code != 0 {
				t.Fatalf("parseFlags = %+v, %d; want options and 0; stderr: %s", opts, code, stderr)
			}
			if opts.reportDrift != tt.wantDrift || opts.policyPath != tt.wantPath {
				t.Errorf("options = %+v, want reportDrift %t and policyPath %q", opts, tt.wantDrift, tt.wantPath)
			}
		})
	}
}

func TestParseFlagsRefusesAnEmptyPolicyPathWhetherOrNotTheFlagIsGivenAValue(t *testing.T) {
	for _, args := range [][]string{{"--ci-policy="}, {"--ci-policy", ""}} {
		stderr := &bytes.Buffer{}

		opts, code := parseFlags(args, stderr)

		if opts != nil || code != 2 || !strings.Contains(stderr.String(), "--ci-policy names no file") {
			t.Errorf("parseFlags(%q) = %+v, %d, stderr %q; want no options, 2 and the empty policy named", args, opts, code, stderr)
		}
	}
	opts, code := parseFlags(nil, &bytes.Buffer{})
	if opts == nil || code != 0 || opts.policyPath != "" {
		t.Errorf("parseFlags without the flag = %+v, %d; want options with no policy", opts, code)
	}
}

func TestRunHelpListsTheReportBaselineDriftFlag(t *testing.T) {
	h := newHarness(t, "", nil)

	code := h.run("--help")

	stderr := h.stderr.String()
	if code != 0 || !strings.Contains(stderr, "-report-baseline-drift") || !strings.Contains(stderr, "[--report-baseline-drift]") {
		t.Errorf("exit code = %d, stderr = %q; want 0 and usage listing -report-baseline-drift", code, stderr)
	}
	if !strings.Contains(stderr, conformance.BaselinePath) {
		t.Errorf("stderr = %q, want the usage to say which file the flag is about", stderr)
	}
	requireNoRequests(t, h)
}

func TestRunWithReportBaselineDriftAloneChecksNoWorkflow(t *testing.T) {
	h := newHarness(t, testToken, organisationRoutes(testOwner, repoJSON{name: "one", licence: "Apache-2.0"}))

	code := h.run("--report-baseline-drift")

	if got, want := h.stderr.String(), "abrosimov: 1 repositories checked, 0 violation(s)\n"; code != 0 || got != want {
		t.Errorf("exit code = %d, stderr = %q; want 0 and %q", code, got, want)
	}
}

func TestCheckWorkflowsWithReportBaselineDriftExitsZeroOnBaselineDriftAlone(t *testing.T) {
	differing := with(conformingRepository(), "baseline.yml", baselineContent+"# edited\n")
	tests := []struct {
		name       string
		stage      fleetpolicy.Stage
		repository checkedRepository
		detail     string
		below      string
	}{
		{"gated, no baseline", fleetpolicy.StageGated, withoutBaseline(conformingRepository()), ": missing", "1"},
		{"gated, a baseline that differs", fleetpolicy.StageGated, differing, ": differs from the rendering", "1"},
		{"strict, no baseline", fleetpolicy.StageStrict, withoutBaseline(conformingRepository()), ": missing", "0"},
		{"strict, a baseline that differs", fleetpolicy.StageStrict, differing, ": differs from the rendering", "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries := cipolicy.Entries{entryOf("one", tt.stage)}
			repositories := []conformance.Repository{listed("one")}
			line := "abrosimov/one: workflow policy: reported as drift at stage " + string(tt.stage) +
				": universal rule baseline: " + baselineFile + tt.detail

			reporting := newHarness(t, testToken, snapshotRoutes("one", tt.repository))
			codeReporting := reporting.tailWith(t, repositories, entries, conformance.ReportBaselineDrift())
			failing := newHarness(t, testToken, snapshotRoutes("one", tt.repository))
			codeFailing := failing.tail(t, repositories, entries)

			if codeReporting != 0 {
				t.Errorf("exit code with the option = %d, want 0; stdout: %s stderr: %s", codeReporting, reporting.stdout, reporting.stderr)
			}
			if first, _, _ := strings.Cut(reporting.stdout.String(), "\n"); !strings.HasPrefix(first, line) {
				t.Errorf("first stdout line = %q, want it to start with %q", first, line)
			}
			wantStderr := "abrosimov: 1 repositories checked, 1 violation(s), 0 failing, " + tt.below + " below strict\n"
			if reporting.stderr.String() != wantStderr {
				t.Errorf("stderr with the option = %q, want %q", reporting.stderr, wantStderr)
			}
			wantVerdict := "workflow policy: fails at stage " + string(tt.stage) + ": universal rule baseline"
			if codeFailing != 1 || !strings.Contains(failing.stdout.String(), wantVerdict) {
				t.Errorf("without the option: exit code = %d, stdout = %q; want 1 and %q", codeFailing, failing.stdout, wantVerdict)
			}
		})
	}
}

func TestCheckWorkflowsWithReportBaselineDriftStillFailsOnAnyOtherUniversalViolation(t *testing.T) {
	ci := strings.Replace(ciContent, "    runs-on: my-runner\n", "    runs-on: my-runner\n    continue-on-error: true\n", 1)
	repository := with(withoutBaseline(conformingRepository()), "ci.yml", ci)
	h := newHarness(t, testToken, snapshotRoutes("one", repository))

	code := h.tailWith(t, []conformance.Repository{listed("one")}, cipolicy.Entries{entryOf("one", fleetpolicy.StageGated)},
		conformance.ReportBaselineDrift())

	if code != 1 {
		t.Errorf("exit code = %d, want 1; stdout: %s stderr: %s", code, h.stdout, h.stderr)
	}
	for _, want := range []string{
		"workflow policy: reported as drift at stage gated: universal rule baseline: ",
		"workflow policy: fails at stage gated: universal rule continue-on-error: ",
	} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Errorf("stdout = %q, want it to contain %q", h.stdout, want)
		}
	}
	if want := "abrosimov: 1 repositories checked, 2 violation(s), 1 failing, 1 below strict\n"; h.stderr.String() != want {
		t.Errorf("stderr = %q, want %q", h.stderr, want)
	}
}
