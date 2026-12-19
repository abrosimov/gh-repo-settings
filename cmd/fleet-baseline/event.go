package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var errEventPathUnset = errors.New("GITHUB_EVENT_PATH is not set: run inside GitHub Actions, which writes the event payload there")

type event struct {
	Before      string `json:"before"`
	PullRequest *struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Repository struct {
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
}

func readEvent(env *environment) (*event, error) {
	path := env.getenv("GITHUB_EVENT_PATH")
	if path == "" {
		return nil, errEventPathUnset
	}
	content, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("reading the event payload: %w", err)
	}
	var payload event
	if err := json.Unmarshal(content, &payload); err != nil {
		return nil, fmt.Errorf("parsing the event payload %s: %w", path, err)
	}
	return &payload, nil
}
