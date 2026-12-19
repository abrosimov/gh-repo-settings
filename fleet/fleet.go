// Package fleet renders the managed baseline workflow from baseline.yml.tmpl and the image reference in
// baseline-image. It lives beside them because go:embed reaches no parent directory, and outside
// internal/ because the fleet-baseline image is built from internal/: an image reference inside the
// build context would change the digest it records.
package fleet

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"text/template"

	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
)

const placeholderDigest = "0000000000000000000000000000000000000000000000000000000000000000"

var (
	ErrPlaceholderImage = errors.New("fleet/baseline-image holds the all-zero placeholder digest: " +
		"no fleet-baseline image has been published yet")
	ErrMalformedImage = errors.New("fleet/baseline-image is not one line " +
		"ghcr.io/abrosimov/fleet-baseline:master@sha256:<64 hex>")
	ErrInvalidRunner = errors.New("runner label must be letters, digits, '.', '_' or '-'")
)

var (
	imagePattern  = regexp.MustCompile(`^ghcr\.io/abrosimov/fleet-baseline:master@sha256:([0-9a-f]{64})$`)
	runnerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

//go:embed baseline.yml.tmpl
var workflowTemplate string

//go:embed baseline-image
var imageFile string

type Workflow struct {
	SHA256  string
	Content []byte
}

type templateFields struct {
	Runner  string
	Stage   string
	Profile string
	Image   string
}

// Render renders the baseline workflow for one repository's stage, profile and runner label, and the
// hex SHA-256 of the rendering.
func Render(stage fleetpolicy.Stage, profile, runner string) (*Workflow, error) {
	if _, err := fleetpolicy.ParseStage(string(stage)); err != nil {
		return nil, err
	}
	if err := fleetpolicy.CheckProfile(profile); err != nil {
		return nil, err
	}
	if !runnerPattern.MatchString(runner) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidRunner, runner)
	}
	image, err := Image()
	if err != nil {
		return nil, err
	}
	// A GitHub expression ${{ … }} opens with the template's own delimiter; this emits its {{ literally.
	source := strings.ReplaceAll(workflowTemplate, "${{", `${{"{{"}}`)
	tmpl, err := template.New("baseline.yml.tmpl").Option("missingkey=error").Parse(source)
	if err != nil {
		return nil, fmt.Errorf("parsing fleet/baseline.yml.tmpl: %w", err)
	}
	var out bytes.Buffer
	fields := templateFields{Runner: runner, Stage: string(stage), Profile: profile, Image: image}
	if err := tmpl.Execute(&out, fields); err != nil {
		return nil, fmt.Errorf("rendering fleet/baseline.yml.tmpl: %w", err)
	}
	sum := sha256.Sum256(out.Bytes())
	return &Workflow{Content: out.Bytes(), SHA256: hex.EncodeToString(sum[:])}, nil
}

func Image() (string, error) {
	image := strings.TrimSuffix(imageFile, "\n")
	match := imagePattern.FindStringSubmatch(image)
	if match == nil {
		return "", ErrMalformedImage
	}
	if match[1] == placeholderDigest {
		return "", ErrPlaceholderImage
	}
	return image, nil
}
