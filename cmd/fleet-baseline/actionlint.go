package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

func runActionlint(_ context.Context, args []string, env *environment) int {
	flags := newFlags("actionlint", "--runner LABEL [--dir ROOT]", env)
	runner := flags.String("runner", "", "runner label of the repository, known to actionlint")
	dir := flags.String("dir", defaultDir, "root of the checked-out repository")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if strings.TrimSpace(*runner) == "" {
		return fail(env.stderr, workflowfacts.ErrRunnerUnset)
	}
	findings, err := workflowfacts.Lint(*dir, *runner)
	if err != nil {
		return fail(env.stderr, err)
	}
	for i := range findings {
		f := &findings[i]
		a := annotation{level: levelError, file: f.File, line: f.Line, column: f.Column, title: "actionlint " + f.Kind, message: f.Message}
		if err := a.write(env.stdout); err != nil {
			return fail(env.stderr, err)
		}
	}
	code := exitAccepted
	if len(findings) > 0 {
		code = exitViolations
	}
	return report(env.stderr, code, fmt.Sprintf("actionlint: %d finding(s)\n", len(findings)))
}
