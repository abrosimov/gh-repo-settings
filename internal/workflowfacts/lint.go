package workflowfacts

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rhysd/actionlint"
	"go.yaml.in/yaml/v4"
)

var ErrRunnerUnset = errors.New("runner label is empty")

type runnerConfig struct {
	SelfHostedRunner struct {
		Labels []string `yaml:"labels"`
	} `yaml:"self-hosted-runner"`
}

// Lint runs actionlint over the workflows Normalise reads, under root, with runner declared as a known
// runner label. The fleet's configuration replaces the repository's .github/actionlint.yaml, so no
// suppression in the repository applies. shellcheck and pyflakes are not run.
func Lint(root, runner string) ([]Finding, error) {
	if strings.TrimSpace(runner) == "" {
		return nil, ErrRunnerUnset
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", root, err)
	}
	paths, err := WorkflowFiles(os.DirFS(absRoot))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return []Finding{}, nil
	}
	linter, err := newLinter(absRoot, runner)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(paths))
	for _, p := range paths {
		files = append(files, filepath.Join(absRoot, filepath.FromSlash(p)))
	}
	project, err := actionlint.NewProject(absRoot)
	if err != nil {
		return nil, fmt.Errorf("reading the actionlint project at %s: %w", absRoot, err)
	}
	errs, err := linter.LintFiles(files, project)
	if err != nil {
		return nil, fmt.Errorf("running actionlint: %w", err)
	}
	findings := make([]Finding, 0, len(errs))
	for _, e := range errs {
		findings = append(findings, Finding{
			File:    filepath.ToSlash(e.Filepath),
			Kind:    e.Kind,
			Message: e.Message,
			Line:    e.Line,
			Column:  e.Column,
		})
	}
	return findings, nil
}

// newLinter passes the runner label through a temporary config file, the only way LinterOptions takes a
// config; NewLinter reads it at once, so the file is removed right after.
func newLinter(workingDir, runner string) (*actionlint.Linter, error) {
	configFile, err := writeRunnerConfig(runner)
	if err != nil {
		return nil, err
	}
	linter, lintErr := actionlint.NewLinter(io.Discard, &actionlint.LinterOptions{
		ConfigFile: configFile,
		WorkingDir: workingDir,
	})
	if joined := errors.Join(lintErr, os.Remove(configFile)); joined != nil {
		return nil, fmt.Errorf("creating the actionlint linter: %w", joined)
	}
	return linter, nil
}

func writeRunnerConfig(runner string) (string, error) {
	var cfg runnerConfig
	cfg.SelfHostedRunner.Labels = []string{runner}
	content, err := yaml.Marshal(&cfg)
	if err != nil {
		return "", fmt.Errorf("encoding the actionlint config: %w", err)
	}
	file, err := os.CreateTemp("", "actionlint-*.yaml")
	if err != nil {
		return "", fmt.Errorf("creating the actionlint config: %w", err)
	}
	_, writeErr := file.Write(content)
	if joined := errors.Join(writeErr, file.Close()); joined != nil {
		return "", errors.Join(fmt.Errorf("writing the actionlint config: %w", joined), os.Remove(file.Name()))
	}
	return file.Name(), nil
}
