package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	exitAccepted   = 0
	exitViolations = 1
	exitError      = 2

	programName = "fleet-baseline"
	defaultDir  = "."
)

type environment struct {
	stdout  io.Writer
	stderr  io.Writer
	getenv  func(string) string
	environ func() []string
}

type subcommand struct {
	run     func(ctx context.Context, args []string, env *environment) int
	name    string
	summary string
}

func main() {
	env := &environment{stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv, environ: os.Environ}
	os.Exit(run(context.Background(), os.Args[1:], env))
}

func subcommands() []subcommand {
	return []subcommand{
		{runPolicy, "policy", "check the workflows against the fleet CI policy"},
		{runActionlint, "actionlint", "lint the workflows with actionlint"},
		{runZizmor, "zizmor", "audit the repository with zizmor"},
		{runGitleaks, "gitleaks", "scan the commits the change adds for secrets"},
		{runGate, "gate", "fail unless every job in $NEEDS succeeded"},
	}
}

func run(ctx context.Context, args []string, env *environment) int {
	if len(args) == 0 {
		return usage(env.stderr, exitError)
	}
	for _, sub := range subcommands() {
		if sub.name == args[0] {
			return sub.run(ctx, args[1:], env)
		}
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		return usage(env.stdout, exitAccepted)
	default:
		if _, err := fmt.Fprintf(env.stderr, "%s: unknown subcommand %q\n", programName, args[0]); err != nil {
			return exitError
		}
		return usage(env.stderr, exitError)
	}
}

func usage(w io.Writer, code int) int {
	header := []string{
		"Usage: " + programName + " <subcommand> [flags]",
		"",
		"Runs one check of the managed baseline workflow over the repository in the working directory.",
		"Exits 0 when accepted, 1 on a violation that fails, 2 when the repository cannot be read or parsed.",
		"",
		"Subcommands:",
	}
	subs := subcommands()
	lines := append(make([]string, 0, len(header)+len(subs)), header...)
	for _, sub := range subs {
		lines = append(lines, fmt.Sprintf("  %-11s %s", sub.name, sub.summary))
	}
	return report(w, code, strings.Join(lines, "\n")+"\n")
}

func newFlags(name, synopsis string, env *environment) *flag.FlagSet {
	flags := flag.NewFlagSet(programName+" "+name, flag.ContinueOnError)
	flags.SetOutput(env.stderr)
	flags.Usage = func() {
		if _, err := io.WriteString(flags.Output(), "Usage: "+programName+" "+name+" "+synopsis+"\n\nFlags:\n"); err != nil {
			return
		}
		flags.PrintDefaults()
	}
	return flags
}

// parseFlags returns false with the exit code when the subcommand must stop: on -h, or on bad arguments.
func parseFlags(flags *flag.FlagSet, args []string) (int, bool) {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitAccepted, false
		}
		return exitError, false
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return exitError, false
	}
	return exitAccepted, true
}

func fail(stderr io.Writer, err error) int {
	return report(stderr, exitError, fmt.Sprintf("%s: %v\n", programName, err))
}

func report(w io.Writer, code int, text string) int {
	if _, err := io.WriteString(w, text); err != nil {
		return exitError
	}
	return code
}
