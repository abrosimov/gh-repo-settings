package workflowfacts

import (
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	usingComposite = "composite"

	// The content of a mapping node alternates keys and values.
	mappingStride = 2
)

// actionMetadata is the part of an action.yml the policy reads. actionlint keeps a composite action's
// steps untyped and without their lines, so they are decoded here.
type actionMetadata struct {
	Runs struct {
		Using string      `yaml:"using"`
		Steps []yaml.Node `yaml:"steps"`
	} `yaml:"runs"`
}

// Value-typed: yaml v4 cannot decode a scalar into a *yaml.Node field. An absent key leaves its node zero.
type actionStep struct {
	Run             yaml.Node `yaml:"run"`
	Shell           yaml.Node `yaml:"shell"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
	Env             yaml.Node `yaml:"env"`
	Uses            yaml.Node `yaml:"uses"`
}

func normaliseAction(file string, content []byte) (*Action, error) {
	var metadata actionMetadata
	if err := yaml.Unmarshal(content, &metadata); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", file, err)
	}
	action := &Action{File: file, Steps: []Step{}}
	if !strings.EqualFold(metadata.Runs.Using, usingComposite) {
		return action, nil
	}
	for i := range metadata.Runs.Steps {
		node := &metadata.Runs.Steps[i]
		var parsed actionStep
		if err := node.Decode(&parsed); err != nil {
			return nil, fmt.Errorf("parsing step %d of %s: %w", i+1, file, err)
		}
		step := Step{
			Run:             nodeValue(&parsed.Run),
			Shell:           nodeValue(&parsed.Shell),
			ContinueOnError: nodeValue(&parsed.ContinueOnError),
			Env:             nodeEnv(&parsed.Env),
			Uses:            parsed.Uses.Value,
			Line:            node.Line,
		}
		action.Steps = append(action.Steps, step)
	}
	return action, nil
}

func nodeValue(n *yaml.Node) *Value {
	if n.IsZero() {
		return nil
	}
	return &Value{Value: n.Value, Line: n.Line}
}

// nodeEnv reads an env: mapping, or a scalar standing for the whole block, as actionlint does for workflows.
func nodeEnv(n *yaml.Node) *Env {
	if n.IsZero() {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return &Env{Expression: nodeValue(n), Vars: []Value{}}
	}
	result := &Env{Vars: make([]Value, 0, len(n.Content)/mappingStride)}
	for i := 0; i+1 < len(n.Content); i += mappingStride {
		result.Vars = append(result.Vars, Value{Value: n.Content[i].Value, Line: n.Content[i].Line})
	}
	slices.SortFunc(result.Vars, func(a, b Value) int { return strings.Compare(a.Value, b.Value) })
	return result
}
