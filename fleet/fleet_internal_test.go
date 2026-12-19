//go:build unit

package fleet

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const (
	publishedDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	imagePrefix     = "ghcr.io/abrosimov/fleet-baseline:master@sha256:"
	publishedImage  = imagePrefix + publishedDigest
	runnerLabel     = "my-runner"
)

func withImageFile(t *testing.T, content string) {
	t.Helper()
	original := imageFile
	imageFile = content
	t.Cleanup(func() { imageFile = original })
}

func renderPublished(t *testing.T, stage fleetpolicy.Stage, runner string) *Workflow {
	t.Helper()
	withImageFile(t, publishedImage+"\n")
	workflow, err := Render(stage, "taskfile", runner)
	if err != nil {
		t.Fatalf("Render(%s, taskfile, %s): %v", stage, runner, err)
	}
	return workflow
}

func TestRenderRefusesTheCommittedPlaceholderImage(t *testing.T) {
	workflow, err := Render(fleetpolicy.StageStrict, "taskfile", runnerLabel)
	if !errors.Is(err, ErrPlaceholderImage) {
		t.Fatalf("Render with the committed baseline-image: error = %v, want ErrPlaceholderImage", err)
	}
	if workflow != nil {
		t.Fatalf("workflow returned with the error: %+v", workflow)
	}
}

func TestRenderRejectsBadArgumentsBeforeLookingAtTheImage(t *testing.T) {
	tests := []struct {
		name    string
		stage   fleetpolicy.Stage
		profile string
		runner  string
		want    error
	}{
		{"unknown stage", "bogus", "taskfile", runnerLabel, fleetpolicy.ErrUnknownStage},
		{"empty stage", "", "taskfile", runnerLabel, fleetpolicy.ErrUnknownStage},
		{"unknown profile", fleetpolicy.StageGated, "bogus", runnerLabel, fleetpolicy.ErrUnknownProfile},
		{"empty profile", fleetpolicy.StageGated, "", runnerLabel, fleetpolicy.ErrUnknownProfile},
		{"runner with a space", fleetpolicy.StageGated, "taskfile", "a b", ErrInvalidRunner},
		{"empty runner", fleetpolicy.StageGated, "taskfile", "", ErrInvalidRunner},
		{"runner starting with a dash", fleetpolicy.StageGated, "taskfile", "-x", ErrInvalidRunner},
		{"runner starting with a dot", fleetpolicy.StageGated, "taskfile", ".x", ErrInvalidRunner},
		{"runner with a slash", fleetpolicy.StageGated, "taskfile", "a/b", ErrInvalidRunner},
		{"runner with a newline", fleetpolicy.StageGated, "taskfile", "a\nb", ErrInvalidRunner},
		{"runner with a trailing newline", fleetpolicy.StageGated, "taskfile", "a\n", ErrInvalidRunner},
		{"runner with template syntax", fleetpolicy.StageGated, "taskfile", "a{{b}}", ErrInvalidRunner},
		{"runner with an expression", fleetpolicy.StageGated, "taskfile", "${{ secrets.X }}", ErrInvalidRunner},
		{"runner with a colon", fleetpolicy.StageGated, "taskfile", "a:b", ErrInvalidRunner},
		{"runner with a quote", fleetpolicy.StageGated, "taskfile", `a"b`, ErrInvalidRunner},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workflow, err := Render(tt.stage, tt.profile, tt.runner)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if workflow != nil {
				t.Fatalf("workflow returned with the error: %+v", workflow)
			}
		})
	}
}

func TestImageAcceptsAPublishedReference(t *testing.T) {
	for name, content := range map[string]string{
		"with a newline":    publishedImage + "\n",
		"without a newline": publishedImage,
	} {
		t.Run(name, func(t *testing.T) {
			withImageFile(t, content)
			image, err := Image()
			if err != nil || image != publishedImage {
				t.Fatalf("Image() = %q, %v", image, err)
			}
		})
	}
}

func TestImageRefusesThePlaceholder(t *testing.T) {
	withImageFile(t, imagePrefix+placeholderDigest+"\n")
	image, err := Image()
	if !errors.Is(err, ErrPlaceholderImage) || image != "" {
		t.Fatalf("Image() = %q, %v, want ErrPlaceholderImage", image, err)
	}
}

func TestImageRefusesMalformedReferences(t *testing.T) {
	tests := map[string]string{
		"empty":                 "",
		"only a newline":        "\n",
		"two newlines":          publishedImage + "\n\n",
		"two lines":             publishedImage + "\n" + publishedImage + "\n",
		"crlf":                  publishedImage + "\r\n",
		"trailing space":        publishedImage + " \n",
		"leading space":         " " + publishedImage,
		"upper-case digest":     imagePrefix + strings.ToUpper(publishedDigest),
		"short digest":          imagePrefix + publishedDigest[:63],
		"long digest":           imagePrefix + publishedDigest + "0",
		"non-hex digest":        imagePrefix + strings.Repeat("g", 64),
		"latest tag":            "ghcr.io/abrosimov/fleet-baseline:latest",
		"tag without digest":    "ghcr.io/abrosimov/fleet-baseline:master",
		"another tag":           "ghcr.io/abrosimov/fleet-baseline:v1@sha256:" + publishedDigest,
		"another repository":    "ghcr.io/evil/fleet-baseline:master@sha256:" + publishedDigest,
		"another registry":      "docker.io/abrosimov/fleet-baseline:master@sha256:" + publishedDigest,
		"another image":         "ghcr.io/abrosimov/other:master@sha256:" + publishedDigest,
		"another digest scheme": "ghcr.io/abrosimov/fleet-baseline:master@sha512:" + publishedDigest,
		"docker scheme":         "docker://" + publishedImage,
		"trailing text":         publishedImage + " # comment",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			withImageFile(t, content)
			image, err := Image()
			if !errors.Is(err, ErrMalformedImage) {
				t.Fatalf("Image() error = %v, want ErrMalformedImage", err)
			}
			if image != "" {
				t.Fatalf("Image() returned %q with the error", image)
			}
		})
	}
}

func TestRenderRefusesAMalformedImageFile(t *testing.T) {
	withImageFile(t, "ghcr.io/abrosimov/fleet-baseline:latest\n")
	if _, err := Render(fleetpolicy.StageStrict, "taskfile", runnerLabel); !errors.Is(err, ErrMalformedImage) {
		t.Fatalf("error = %v, want ErrMalformedImage", err)
	}
}

func TestRenderFillsEveryField(t *testing.T) {
	workflow := renderPublished(t, fleetpolicy.StageGated, runnerLabel)
	text := string(workflow.Content)
	if strings.Contains(text, "<no value>") {
		t.Fatalf("a field was left empty:\n%s", text)
	}
	if got := strings.Count(text, "uses: docker://"+publishedImage); got != 5 {
		t.Fatalf("the image is used %d times, want once per job (5)", got)
	}
	if got := strings.Count(text, "runs-on: "+runnerLabel); got != 5 {
		t.Fatalf("the runner label is used %d times, want once per job (5)", got)
	}
	for _, want := range []string{
		"args: actionlint --runner " + runnerLabel,
		"args: policy --stage gated --profile taskfile --runner " + runnerLabel,
		"args: gitleaks",
		"args: zizmor",
		"args: gate",
		"${{ github.token }}",
		"${{ toJSON(needs) }}",
		"${{ github.event_name == 'pull_request' }}",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the rendering lacks %q:\n%s", want, text)
		}
	}
}

func TestRenderChecksumIsTheSHA256OfTheContent(t *testing.T) {
	workflow := renderPublished(t, fleetpolicy.StageStrict, runnerLabel)
	sum := sha256.Sum256(workflow.Content)
	if workflow.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 = %s, want the hex SHA-256 of Content", workflow.SHA256)
	}
	again := renderPublished(t, fleetpolicy.StageStrict, runnerLabel)
	if again.SHA256 != workflow.SHA256 || !bytes.Equal(again.Content, workflow.Content) {
		t.Fatal("the same inputs render differently")
	}
}

func TestRenderChangesWithEachInput(t *testing.T) {
	base := renderPublished(t, fleetpolicy.StageGated, runnerLabel)
	stage := renderPublished(t, fleetpolicy.StageStrict, runnerLabel)
	runner := renderPublished(t, fleetpolicy.StageGated, "other-runner")
	if base.SHA256 == stage.SHA256 || base.SHA256 == runner.SHA256 || stage.SHA256 == runner.SHA256 {
		t.Fatal("the checksum does not follow the stage and the runner")
	}
	withImageFile(t, imagePrefix+strings.Repeat("a", 64)+"\n")
	other, err := Render(fleetpolicy.StageGated, "taskfile", runnerLabel)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if other.SHA256 == base.SHA256 {
		t.Fatal("the checksum does not follow the image")
	}
}

func TestRenderAcceptsEveryStageAndTheValidRunnerSpellings(t *testing.T) {
	for _, stage := range fleetpolicy.Stages() {
		for _, runner := range []string{"a", "A1", "self-hosted", "my.runner_2", "9lives"} {
			workflow := renderPublished(t, stage, runner)
			if !strings.Contains(string(workflow.Content), "--stage "+string(stage)+" ") {
				t.Fatalf("stage %s is not in the policy step", stage)
			}
			if _, err := workflowfacts.NormaliseWorkflow("baseline.yml", workflow.Content); err != nil {
				t.Fatalf("stage %s, runner %s renders unparsable YAML: %v", stage, runner, err)
			}
		}
	}
}

func TestRenderedBaselinePassesTheFleetPolicyAtStrict(t *testing.T) {
	workflow := renderPublished(t, fleetpolicy.StageStrict, runnerLabel)
	requirePolicyClean(t, workflow.Content)
}

func TestTemplateWithItsFieldsSubstitutedPassesTheFleetPolicyAtStrict(t *testing.T) {
	substituted := strings.NewReplacer(
		"{{ .Runner }}", runnerLabel,
		"{{ .Stage }}", "strict",
		"{{ .Profile }}", "taskfile",
		"{{ .Image }}", publishedImage,
	).Replace(workflowTemplate)
	if strings.Contains(substituted, "{{ .") {
		t.Fatalf("the template uses a field this test does not know:\n%s", substituted)
	}
	requirePolicyClean(t, []byte(substituted))
}

func requirePolicyClean(t *testing.T, content []byte) {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string][]byte{
		".github/workflows/baseline.yml": content,
		"Taskfile.yml":                   []byte("version: '3'\n"),
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
	repo, unparsable, err := workflowfacts.Normalise(os.DirFS(root))
	if err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if len(unparsable) != 0 {
		t.Fatalf("the managed baseline has files that are not YAML: %v", unparsable)
	}
	repo.Name = "abrosimov/proj"
	repo.DefaultBranch = "master"
	if repo.Lint, err = workflowfacts.Lint(root, runnerLabel); err != nil {
		t.Fatalf("Lint: %v", err)
	}
	engine, err := fleetpolicy.NewEngine(t.Context())
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	violations, err := engine.Evaluate(t.Context(), repo, "taskfile")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	for _, v := range violations {
		t.Errorf("the managed baseline violates %s (%s) at %s:%d: %s", v.Rule, v.Group, v.File, v.Line, v.Message)
	}
}
