package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
)

const (
	summaryFileMode = 0o600

	undeclaredStage = "off (not in the CI policy)"
)

// stageRow is a checked repository below the strict stage.
type stageRow struct {
	repository string
	stage      string
}

// checkWorkflows adds the workflow violations of every checked repository past the off stage to the
// result, and returns the checked repositories below strict, sorted by name.
func checkWorkflows(ctx context.Context, client *conformance.GitHubClient, repositories []conformance.Repository,
	entries cipolicy.Entries, result *conformance.Result, options ...conformance.CheckerOption,
) ([]stageRow, error) {
	var checker *conformance.WorkflowChecker
	var belowStrict []stageRow
	for i := range repositories {
		repo := &repositories[i]
		if repo.Skipped() {
			continue
		}
		fullName := repo.Owner + "/" + repo.Name
		entry, declared := entries.Find(repo.Name)
		if !declared {
			belowStrict = append(belowStrict, stageRow{repository: fullName, stage: undeclaredStage})
			continue
		}
		if entry.Setting.Stage != fleetpolicy.StageStrict {
			belowStrict = append(belowStrict, stageRow{repository: fullName, stage: string(entry.Setting.Stage)})
		}
		if entry.Setting.Stage == fleetpolicy.StageOff {
			continue
		}
		if checker == nil {
			var err error
			if checker, err = conformance.NewWorkflowChecker(ctx, options...); err != nil {
				return nil, err
			}
		}
		snapshot, err := client.ReadWorkflows(ctx, repo)
		if err != nil {
			return nil, err
		}
		violations, err := checker.Check(ctx, repo, snapshot, entry)
		if err != nil {
			return nil, err
		}
		result.Violations = append(result.Violations, violations...)
	}
	slices.SortStableFunc(result.Violations, func(a, b conformance.Violation) int {
		return cmp.Compare(a.Repository, b.Repository)
	})
	slices.SortFunc(belowStrict, func(a, b stageRow) int { return cmp.Compare(a.repository, b.repository) })
	return belowStrict, nil
}

// printBelowStrict lists the repositories below strict on stdout and, when GitHub provides one, in the
// step summary, so a partial rollout stays visible on every run.
func printBelowStrict(env *environment, owner string, rows []stageRow) error {
	for _, row := range rows {
		if _, err := fmt.Fprintf(env.stdout, "below strict: %s: stage %s\n", row.repository, row.stage); err != nil {
			return fmt.Errorf("writing the repositories below strict: %w", err)
		}
	}
	path := env.getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return nil
	}
	lines := []string{"### Fleet CI policy of " + owner + ": repositories below strict", ""}
	if len(rows) == 0 {
		lines = append(lines, "Every checked repository is at the strict stage.")
	} else {
		lines = append(lines, "| Repository | Stage |", "|---|---|")
	}
	for _, row := range rows {
		lines = append(lines, "| "+row.repository+" | "+row.stage+" |")
	}
	return appendSummary(path, strings.Join(lines, "\n")+"\n")
}

func appendSummary(path, text string) (err error) {
	file, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_CREATE|os.O_WRONLY, summaryFileMode)
	if err != nil {
		return fmt.Errorf("opening the step summary: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("closing the step summary: %w", closeErr)
		}
	}()
	if _, err := file.WriteString(text); err != nil {
		return fmt.Errorf("writing the step summary: %w", err)
	}
	return nil
}
