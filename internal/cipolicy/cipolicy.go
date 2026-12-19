// Package cipolicy reads the fleet CI policy of one owner, the value of the ci_policy output of the
// owner's OpenTofu stack, from the file CI writes it to. Every field is checked here, so the rest of the
// code trusts a Policy.
package cipolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/abrosimov/gh-repo-settings/fleet"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
)

const maxFileBytes = 1 << 20

var (
	ErrMalformed     = errors.New("malformed CI policy")
	ErrOwnerMismatch = errors.New("the CI policy is for another owner")

	repositoryNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type Setting struct {
	Stage   fleetpolicy.Stage
	Profile string
	Runner  string
}

type Policy struct {
	settings map[string]Setting
	names    map[string]string
	Owner    string
}

// Entry is a repository the policy names, with its setting and the baseline workflow rendered for it;
// Baseline is nil at the off stage.
type Entry struct {
	Baseline *fleet.Workflow
	Setting  Setting
	Name     string
}

type Entries []Entry

type document struct {
	Repositories map[string]repositoryDocument `json:"repositories"`
	Owner        string                        `json:"owner"`
}

type repositoryDocument struct {
	Stage   string `json:"stage"`
	Profile string `json:"profile"`
	Runner  string `json:"runner"`
}

func Read(path string) (*Policy, error) {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("opening the CI policy: %w", err)
	}
	policy, parseErr := Parse(file)
	if closeErr := file.Close(); closeErr != nil && parseErr == nil {
		return nil, fmt.Errorf("closing the CI policy %s: %w", path, closeErr)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("reading the CI policy %s: %w", path, parseErr)
	}
	return policy, nil
}

// Parse reads exactly one JSON object with the fields owner and repositories and nothing else.
func Parse(r io.Reader) (*Policy, error) {
	content, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading: %w", err)
	}
	if len(content) > maxFileBytes {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrMalformed, maxFileBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	var doc *document
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: data after the policy object", ErrMalformed)
	}
	return fromDocument(doc)
}

func fromDocument(doc *document) (*Policy, error) {
	switch {
	case doc == nil:
		return nil, fmt.Errorf("%w: null instead of an object", ErrMalformed)
	case strings.TrimSpace(doc.Owner) == "":
		return nil, fmt.Errorf("%w: owner is missing or empty", ErrMalformed)
	case doc.Repositories == nil:
		return nil, fmt.Errorf("%w: repositories is missing or null", ErrMalformed)
	default:
	}
	policy := &Policy{Owner: doc.Owner, settings: map[string]Setting{}, names: map[string]string{}}
	for name, repo := range doc.Repositories {
		setting, err := toSetting(name, &repo)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(name)
		if other, ok := policy.names[key]; ok {
			return nil, fmt.Errorf("%w: repositories %q and %q differ only in case", ErrMalformed, other, name)
		}
		policy.names[key] = name
		policy.settings[key] = setting
	}
	return policy, nil
}

func toSetting(name string, repo *repositoryDocument) (Setting, error) {
	if !repositoryNamePattern.MatchString(name) || name == "." || name == ".." {
		return Setting{}, fmt.Errorf("%w: %q is not a repository name", ErrMalformed, name)
	}
	stage, err := fleetpolicy.ParseStage(repo.Stage)
	if err != nil {
		return Setting{}, fmt.Errorf("%w: repository %s: %w", ErrMalformed, name, err)
	}
	if err := fleetpolicy.CheckProfile(repo.Profile); err != nil {
		return Setting{}, fmt.Errorf("%w: repository %s: %w", ErrMalformed, name, err)
	}
	if strings.TrimSpace(repo.Runner) == "" {
		return Setting{}, fmt.Errorf("%w: repository %s: runner is missing or empty", ErrMalformed, name)
	}
	return Setting{Stage: stage, Profile: repo.Profile, Runner: repo.Runner}, nil
}

func (p *Policy) CheckOwner(owner string) error {
	if !strings.EqualFold(p.Owner, owner) {
		return fmt.Errorf("%w: it names %s, not %s", ErrOwnerMismatch, p.Owner, owner)
	}
	return nil
}

// Find looks the repository up as GitHub does, ignoring case.
func (e Entries) Find(name string) (*Entry, bool) {
	for i := range e {
		if strings.EqualFold(e[i].Name, name) {
			return &e[i], true
		}
	}
	return nil, false
}

// Entries lists every repository the policy names, sorted by name, each past the off stage with its
// rendered baseline workflow. Rendering fails, with fleet.ErrPlaceholderImage among other reasons,
// before any repository is touched.
func (p *Policy) Entries() (Entries, error) {
	keys := make([]string, 0, len(p.names))
	for key := range p.names {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	entries := make(Entries, 0, len(keys))
	for _, key := range keys {
		entry := Entry{Name: p.names[key], Setting: p.settings[key]}
		if entry.Setting.Stage != fleetpolicy.StageOff {
			baseline, err := fleet.Render(entry.Setting.Stage, entry.Setting.Profile, entry.Setting.Runner)
			if err != nil {
				return nil, fmt.Errorf("rendering the baseline workflow of %s/%s: %w", p.Owner, entry.Name, err)
			}
			entry.Baseline = baseline
		}
		entries = append(entries, entry)
	}
	return entries, nil
}
