//go:build unit

package blocked_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/blocked"
)

var errWriteRefused = errors.New("write refused")

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errWriteRefused }

const (
	tableHeader    = "| Kind | Repository | Where | Who | Since |\n|---|---|---|---|---|\n"
	missingCheck   = blocked.KindMissingCheck
	stuckCheck     = blocked.KindStuckCheck
	stuckRun       = blocked.KindStuckRun
	neverStarted   = blocked.KindNeverStarted
	blockedByRule  = blocked.KindBlockedByRule
	pullLinkTwelve = "https://github.com/abrosimov/proj/pull/12"
)

func render(t *testing.T, findings []blocked.Finding) string {
	t.Helper()
	var out bytes.Buffer
	if err := blocked.Render(&out, findings, now); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return out.String()
}

func finding(kind blocked.Kind, repository, place, name string) blocked.Finding {
	return blocked.Finding{Kind: kind, Repository: repository, Place: place, Name: name, Since: ago(time.Hour)}
}

func rowsOf(output string) []string {
	return strings.Split(strings.TrimSuffix(output, "\n"), "\n")[2:]
}

func TestRenderOfNoFindingsIsExactlyTheNoneFoundLine(t *testing.T) {
	for name, findings := range map[string][]blocked.Finding{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			if got, want := render(t, findings), "No blocked pipelines\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}

func TestRenderWritesAHeaderAndOneRowPerFinding(t *testing.T) {
	f := blocked.Finding{
		Kind: missingCheck, Repository: "abrosimov/proj", Place: "#12", Name: "required",
		Link: pullLinkTwelve, Who: "author-12", Since: now.Add(-(2*time.Hour + 3*time.Minute)),
	}

	got := render(t, []blocked.Finding{f})

	want := tableHeader + "| missing required check | abrosimov/proj | [#12 · required](" + pullLinkTwelve + ") | author-12 | 2h 3m |\n"
	if got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestRenderLeavesOutWhatAFindingDoesNotHave(t *testing.T) {
	cases := []struct {
		name    string
		finding blocked.Finding
		want    string
	}{
		{
			"no name",
			blocked.Finding{Kind: blockedByRule, Repository: "o/r", Place: "#3", Link: "https://x/3", Who: "w", Since: ago(time.Hour)},
			"| blocked by a rule | o/r | [#3](https://x/3) | w | 1h 0m |",
		},
		{
			"no link",
			blocked.Finding{Kind: stuckRun, Repository: "o/r", Place: "main", Name: "ci", Who: "w", Since: ago(time.Hour)},
			"| stuck run | o/r | main · ci | w | 1h 0m |",
		},
		{
			"no name and no link",
			blocked.Finding{Kind: neverStarted, Repository: "o/r", Place: "main", Who: "w", Since: ago(time.Hour)},
			"| workflow never started | o/r | main | w | 1h 0m |",
		},
		{
			"nobody to blame",
			blocked.Finding{Kind: stuckCheck, Repository: "o/r", Place: "#3", Name: "lint", Link: "https://x/j", Since: ago(time.Hour)},
			"| stuck check | o/r | [#3 · lint](https://x/j) |  | 1h 0m |",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := render(t, []blocked.Finding{tc.finding}), tableHeader+tc.want+"\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}

func TestRenderOrdersRowsByKindThenRepositoryThenPlaceThenName(t *testing.T) {
	findings := []blocked.Finding{
		finding(blockedByRule, "o/a", "#1", ""),
		finding(neverStarted, "o/a", "main", "ci"),
		finding(stuckRun, "o/b", "main", "ci"),
		finding(stuckRun, "o/a", "release", "ci"),
		finding(stuckRun, "o/a", "main", "deploy"),
		finding(stuckRun, "o/a", "main", "build"),
		finding(stuckCheck, "o/a", "#2", "lint"),
		finding(missingCheck, "o/b", "#1", "required"),
		finding(missingCheck, "o/a", "#2", "required"),
		finding(missingCheck, "o/a", "#1", "required"),
		finding(missingCheck, "o/a", "#1", "lint"),
	}
	want := []string{
		"| missing required check | o/a | #1 · lint |",
		"| missing required check | o/a | #1 · required |",
		"| missing required check | o/a | #2 · required |",
		"| missing required check | o/b | #1 · required |",
		"| stuck check | o/a | #2 · lint |",
		"| stuck run | o/a | main · build |",
		"| stuck run | o/a | main · deploy |",
		"| stuck run | o/a | release · ci |",
		"| stuck run | o/b | main · ci |",
		"| workflow never started | o/a | main · ci |",
		"| blocked by a rule | o/a | #1 |",
	}

	rows := rowsOf(render(t, findings))

	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d: %v", len(rows), len(want), rows)
	}
	for i := range rows {
		if !strings.HasPrefix(rows[i], want[i]) {
			t.Errorf("row %d = %q, want it to start with %q", i, rows[i], want[i])
		}
	}
}

func TestRenderOrdersPullRequestsByNumberAndBranchesByName(t *testing.T) {
	findings := []blocked.Finding{
		finding(stuckRun, "o/a", "main", "ci"),
		finding(stuckRun, "o/a", "#100", "ci"),
		finding(stuckRun, "o/a", "feature", "ci"),
		finding(stuckRun, "o/a", "#9", "ci"),
		finding(stuckRun, "o/a", "#10", "ci"),
		finding(stuckRun, "o/b", "#2", "ci"),
		finding(stuckRun, "o/a", "#1", "ci"),
	}
	want := []string{"o/a | #1 ", "o/a | #9 ", "o/a | #10 ", "o/a | #100 ", "o/a | feature ", "o/a | main ", "o/b | #2 "}

	rows := rowsOf(render(t, findings))

	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d: %v", len(rows), len(want), rows)
	}
	for i := range rows {
		if !strings.Contains(rows[i], want[i]) {
			t.Errorf("row %d = %q, want it to hold %q", i, rows[i], want[i])
		}
	}
}

func TestRenderKeepsTheOrderOfFindingsThatSortEqually(t *testing.T) {
	first := finding(stuckRun, "o/a", "main", "ci")
	first.Who = "first"
	second := finding(stuckRun, "o/a", "main", "ci")
	second.Who = "second"

	rows := rowsOf(render(t, []blocked.Finding{first, second}))

	if len(rows) != 2 || !strings.Contains(rows[0], "| first |") || !strings.Contains(rows[1], "| second |") {
		t.Errorf("rows = %v, want first before second", rows)
	}
}

func TestRenderDoesNotReorderTheCallersSlice(t *testing.T) {
	findings := []blocked.Finding{finding(blockedByRule, "o/z", "#1", ""), finding(missingCheck, "o/a", "#1", "required")}

	render(t, findings)

	if findings[0].Kind != blockedByRule || findings[1].Kind != missingCheck {
		t.Errorf("findings = %+v, want the caller's order kept", findings)
	}
}

func TestRenderEscapesWhatWouldBreakAMarkdownTableCell(t *testing.T) {
	cases := []struct {
		name    string
		finding blocked.Finding
		want    string
	}{
		{
			"a pipe in the repository",
			blocked.Finding{Kind: stuckRun, Repository: "o/a|b", Place: "main", Who: "w", Since: ago(0)},
			"| stuck run | o/a\\|b | main | w | 0m |",
		},
		{
			"brackets in the place and the name",
			blocked.Finding{Kind: stuckRun, Repository: "o/r", Place: "feat[1]", Name: "ci [x]", Link: "https://x/1", Who: "w", Since: ago(0)},
			"| stuck run | o/r | [feat\\[1\\] · ci \\[x\\]](https://x/1) | w | 0m |",
		},
		{
			"a pipe in the name",
			blocked.Finding{Kind: stuckRun, Repository: "o/r", Place: "main", Name: "a|b", Who: "w", Since: ago(0)},
			"| stuck run | o/r | main · a\\|b | w | 0m |",
		},
		{
			"a backslash is doubled so it cannot escape the next character",
			blocked.Finding{Kind: stuckRun, Repository: "o/r", Place: `fix\|`, Who: "w", Since: ago(0)},
			`| stuck run | o/r | fix\\\| | w | 0m |`,
		},
		{
			"newlines become spaces in the name and the actor",
			blocked.Finding{Kind: stuckRun, Repository: "o/r", Place: "main", Name: "one\ntwo", Who: "x\r\ny", Since: ago(0)},
			"| stuck run | o/r | main · one two | x  y | 0m |",
		},
		{
			"a newline in the place",
			blocked.Finding{Kind: stuckRun, Repository: "o/r", Place: "ma\nin", Who: "w", Since: ago(0)},
			"| stuck run | o/r | ma in | w | 0m |",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, []blocked.Finding{tc.finding})

			if want := tableHeader + tc.want + "\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			if lines := strings.Count(got, "\n"); lines != 3 {
				t.Errorf("output has %d lines, want 3: a finding is one row", lines)
			}
		})
	}
}

func TestRenderShowsTheAgeFromTheMomentOfTheReport(t *testing.T) {
	cases := []struct {
		age  time.Duration
		want string
	}{
		{0, "0m"},
		{59 * time.Second, "0m"},
		{time.Minute, "1m"},
		{5 * time.Minute, "5m"},
		{59*time.Minute + 59*time.Second, "59m"},
		{time.Hour, "1h 0m"},
		{2*time.Hour + 3*time.Minute, "2h 3m"},
		{2*time.Hour + 3*time.Minute + 59*time.Second, "2h 3m"},
		{23*time.Hour + 59*time.Minute, "23h 59m"},
		{24 * time.Hour, "1d 0h"},
		{3*24*time.Hour + 4*time.Hour, "3d 4h"},
		{3*24*time.Hour + 4*time.Hour + 59*time.Minute, "3d 4h"},
		{-5 * time.Minute, "0m"},
	}
	for _, tc := range cases {
		t.Run(tc.want+" for "+tc.age.String(), func(t *testing.T) {
			f := finding(stuckRun, "o/r", "main", "")
			f.Since = ago(tc.age)

			rows := rowsOf(render(t, []blocked.Finding{f}))

			if want := " | " + tc.want + " |"; len(rows) != 1 || !strings.HasSuffix(rows[0], want) {
				t.Errorf("rows = %q, want one ending in %q", rows, want)
			}
		})
	}
}

func TestRenderReportsAFailedWrite(t *testing.T) {
	cases := map[string][]blocked.Finding{
		"no findings":   nil,
		"some findings": {finding(stuckRun, "o/r", "main", "ci")},
	}
	for name, findings := range cases {
		t.Run(name, func(t *testing.T) {
			err := blocked.Render(refusingWriter{}, findings, now)

			if !errors.Is(err, errWriteRefused) {
				t.Fatalf("err = %v, want %v", err, errWriteRefused)
			}
			if want := "writing the report: "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("err = %q, want it to start with %q", err, want)
			}
		})
	}
}
