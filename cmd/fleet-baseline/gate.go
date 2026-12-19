package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const resultSuccess = "success"

var (
	errNeedsUnset = errors.New("NEEDS is not set: pass ${{ toJSON(needs) }} in it")
	errNeedsEmpty = errors.New("NEEDS names no job: the gate has nothing to stand for")
)

type need struct {
	Result string `json:"result"`
}

func runGate(_ context.Context, args []string, env *environment) int {
	flags := newFlags("gate", "", env)
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	raw := env.getenv("NEEDS")
	if raw == "" {
		return fail(env.stderr, errNeedsUnset)
	}
	var needs map[string]need
	if err := json.Unmarshal([]byte(raw), &needs); err != nil {
		return fail(env.stderr, fmt.Errorf("parsing NEEDS: %w", err))
	}
	if len(needs) == 0 {
		return fail(env.stderr, errNeedsEmpty)
	}
	jobs := make([]string, 0, len(needs))
	for job := range needs {
		jobs = append(jobs, job)
	}
	slices.Sort(jobs)
	var failed []string
	for _, job := range jobs {
		if result := needs[job].Result; result != resultSuccess {
			failed = append(failed, fmt.Sprintf("%s (%s)", job, result))
		}
	}
	if len(failed) > 0 {
		a := annotation{level: levelError, message: "Jobs that did not succeed: " + strings.Join(failed, ", ")}
		if err := a.write(env.stdout); err != nil {
			return fail(env.stderr, err)
		}
		return exitViolations
	}
	return report(env.stderr, exitAccepted, fmt.Sprintf("gate: %d job(s) succeeded\n", len(jobs)))
}
