// Package fleetpolicy evaluates the fleet CI policy, written in Rego under policies/, over the facts of one
// repository. The universal rules hold for every toolchain; each directory under policies/toolchain is a
// profile whose rules hold for repositories built with that toolchain.
package fleetpolicy

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/storage/inmem"

	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

type Stage string

const (
	StageOff    Stage = "off"
	StageSynced Stage = "synced"
	StageGated  Stage = "gated"
	StageStrict Stage = "strict"
)

type Group string

const (
	GroupUniversal Group = "universal"
	GroupToolchain Group = "toolchain"
)

const (
	policiesDir   = "policies"
	toolchainsDir = policiesDir + "/toolchain"
	allowlistFile = policiesDir + "/allowlist.json"

	universalQuery = "data.fleet.universal.violation"

	RuleWorkflowSyntax = "workflow-syntax"
)

var (
	ErrUnknownStage   = errors.New("unknown stage")
	ErrUnknownProfile = errors.New("unknown profile")
)

//go:embed policies
var policies embed.FS

type Violation struct {
	Rule    string `json:"rule"`
	File    string `json:"file"`
	Message string `json:"message"`
	Group   Group  `json:"-"`
	Line    int    `json:"line"`
}

type Engine struct {
	universal  rego.PreparedEvalQuery
	toolchains map[string]rego.PreparedEvalQuery
}

func Stages() []Stage {
	return []Stage{StageOff, StageSynced, StageGated, StageStrict}
}

func ParseStage(s string) (Stage, error) {
	stage := Stage(s)
	if !slices.Contains(Stages(), stage) {
		return "", fmt.Errorf("%w %q: want one of %s", ErrUnknownStage, s, joinStages())
	}
	return stage, nil
}

// Fails reports whether a violation of the group fails the check at this stage; any other violation the
// stage checks is reported only.
func (s Stage) Fails(g Group) bool {
	switch s {
	case StageStrict:
		return true
	case StageGated:
		return g == GroupUniversal
	case StageOff, StageSynced:
		return false
	default:
		return false
	}
}

// Profiles lists the toolchain profiles, one per directory under policies/toolchain.
func Profiles() []string {
	entries, err := fs.ReadDir(policies, toolchainsDir)
	if err != nil {
		return []string{}
	}
	profiles := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			profiles = append(profiles, entry.Name())
		}
	}
	return profiles
}

func CheckProfile(profile string) error {
	if !slices.Contains(Profiles(), profile) {
		return fmt.Errorf("%w %q: want one of %s", ErrUnknownProfile, profile, strings.Join(Profiles(), ", "))
	}
	return nil
}

// NewEngine compiles the policies once; Evaluate may then be called for any number of repositories.
func NewEngine(ctx context.Context) (*Engine, error) {
	options, err := baseOptions()
	if err != nil {
		return nil, err
	}
	universal, err := prepare(ctx, options, universalQuery)
	if err != nil {
		return nil, err
	}
	engine := &Engine{universal: universal, toolchains: map[string]rego.PreparedEvalQuery{}}
	for _, profile := range Profiles() {
		query, err := prepare(ctx, options, "data.fleet.toolchain."+profile+".violation")
		if err != nil {
			return nil, err
		}
		engine.toolchains[profile] = query
	}
	return engine, nil
}

// Evaluate returns the violations of the universal rules and of the profile's rules, sorted by file and line.
func (e *Engine) Evaluate(ctx context.Context, repo *workflowfacts.Repository, profile string) ([]Violation, error) {
	toolchain, ok := e.toolchains[profile]
	if !ok {
		return nil, CheckProfile(profile)
	}
	input, err := ast.InterfaceToValue(repo)
	if err != nil {
		return nil, fmt.Errorf("converting the facts of %s: %w", repo.Name, err)
	}
	universal, err := evaluate(ctx, e.universal, input, GroupUniversal)
	if err != nil {
		return nil, err
	}
	profiled, err := evaluate(ctx, toolchain, input, GroupToolchain)
	if err != nil {
		return nil, err
	}
	universal = append(universal, profiled...)
	slices.SortFunc(universal, func(a, b Violation) int {
		return cmp.Or(
			strings.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			strings.Compare(a.Rule, b.Rule),
			strings.Compare(a.Message, b.Message),
		)
	})
	return universal, nil
}

// SyntaxViolations reports each workflow or action file that is not YAML as a universal violation, since
// none of the other rules can read it.
func SyntaxViolations(unparsable []workflowfacts.Unparsable) []Violation {
	violations := make([]Violation, 0, len(unparsable))
	for _, u := range unparsable {
		violations = append(violations, Violation{
			Rule: RuleWorkflowSyntax, File: u.File, Message: u.Err.Error(), Group: GroupUniversal,
		})
	}
	return violations
}

func baseOptions() ([]func(*rego.Rego), error) {
	allowlist, err := policies.ReadFile(allowlistFile)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", allowlistFile, err)
	}
	value, err := ast.ValueFromReader(bytes.NewReader(allowlist))
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", allowlistFile, err)
	}
	data := ast.NewObject(ast.Item(ast.StringTerm("fleet"),
		ast.ObjectTerm(ast.Item(ast.StringTerm("allowlist"), ast.NewTerm(value)))))
	options := []func(*rego.Rego){rego.Store(inmem.NewFromASTObject(data)), rego.Strict(true)}
	err = fs.WalkDir(policies, policiesDir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || path.Ext(p) != ".rego" {
			return nil
		}
		source, err := policies.ReadFile(p)
		if err != nil {
			return fmt.Errorf("reading %s: %w", p, err)
		}
		options = append(options, rego.Module(p, string(source)))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("loading the policies: %w", err)
	}
	return options, nil
}

func prepare(ctx context.Context, base []func(*rego.Rego), query string) (rego.PreparedEvalQuery, error) {
	options := append(slices.Clip(base), rego.Query(query))
	prepared, err := rego.New(options...).PrepareForEval(ctx)
	if err != nil {
		return rego.PreparedEvalQuery{}, fmt.Errorf("compiling %s: %w", query, err)
	}
	return prepared, nil
}

func evaluate(ctx context.Context, query rego.PreparedEvalQuery, input ast.Value, group Group) ([]Violation, error) {
	results, err := query.Eval(ctx, rego.EvalParsedInput(input))
	if err != nil {
		return nil, fmt.Errorf("evaluating the %s rules: %w", group, err)
	}
	if len(results) == 0 || len(results[0].Expressions) == 0 {
		return []Violation{}, nil
	}
	encoded, err := json.Marshal(results[0].Expressions[0].Value)
	if err != nil {
		return nil, fmt.Errorf("encoding the %s violations: %w", group, err)
	}
	var violations []Violation
	if err := json.Unmarshal(encoded, &violations); err != nil {
		return nil, fmt.Errorf("decoding the %s violations: %w", group, err)
	}
	for i := range violations {
		violations[i].Group = group
	}
	return violations, nil
}

func joinStages() string {
	names := make([]string, 0, len(Stages()))
	for _, s := range Stages() {
		names = append(names, string(s))
	}
	return strings.Join(names, ", ")
}
