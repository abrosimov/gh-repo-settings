//go:build unit

package cipolicy_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/abrosimov/gh-repo-settings/fleet"
	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
)

const (
	testOwner = "abrosimov"
	maxBytes  = 1 << 20

	pretty = `{
  "owner": "abrosimov",
  "repositories": {
    "alpha": {
      "stage": "off",
      "profile": "taskfile",
      "runner": "ubuntu-26.04"
    },
    "beta": {
      "stage": "off",
      "profile": "taskfile",
      "runner": "my-runner"
    }
  }
}
`
	compact = `{"owner":"abrosimov","repositories":{"alpha":{"stage":"off","profile":"taskfile","runner":"ubuntu-26.04"},` +
		`"beta":{"stage":"off","profile":"taskfile","runner":"my-runner"}}}`
)

var errBoom = errors.New("reader broke")

func repository(stage, profile, runner string) string {
	return `{"stage":"` + stage + `","profile":"` + profile + `","runner":"` + runner + `"}`
}

func offRepository() string { return repository("off", "taskfile", "ubuntu-26.04") }

func policyOf(repositories string) string {
	return `{"owner":"` + testOwner + `","repositories":{` + repositories + `}}`
}

func parse(t *testing.T, document string) *cipolicy.Policy {
	t.Helper()
	policy, err := cipolicy.Parse(strings.NewReader(document))
	if err != nil {
		t.Fatalf("Parse(%q): %v", document, err)
	}
	return policy
}

func entriesOf(t *testing.T, document string) cipolicy.Entries {
	t.Helper()
	entries, err := parse(t, document).Entries()
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	return entries
}

func names(entries cipolicy.Entries) []string {
	listed := make([]string, 0, len(entries))
	for i := range entries {
		listed = append(listed, entries[i].Name)
	}
	return listed
}

type infiniteSpaces struct{}

func (infiniteSpaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestParseAcceptsPrettyAndCompactDocuments(t *testing.T) {
	for name, document := range map[string]string{"pretty": pretty, "compact": compact} {
		t.Run(name, func(t *testing.T) {
			policy := parse(t, document)

			if policy.Owner != testOwner {
				t.Errorf("Owner = %q, want %q", policy.Owner, testOwner)
			}
			entries, err := policy.Entries()
			if err != nil {
				t.Fatalf("Entries: %v", err)
			}
			if got, want := names(entries), []string{"alpha", "beta"}; !slices.Equal(got, want) {
				t.Errorf("entries = %v, want %v", got, want)
			}
			want := cipolicy.Setting{Stage: fleetpolicy.StageOff, Profile: "taskfile", Runner: "my-runner"}
			if got := entries[1].Setting; got != want {
				t.Errorf("setting of beta = %+v, want %+v", got, want)
			}
		})
	}
}

func TestParseAcceptsAnEmptyRepositoryMapAndTrailingWhitespace(t *testing.T) {
	policy := parse(t, `{"owner":"abrosimov","repositories":{}}`+" \n\t\n")

	entries, err := policy.Entries()
	if err != nil || len(entries) != 0 {
		t.Errorf("Entries = %v, %v; want none and no error", entries, err)
	}
}

func TestParseKeepsTheOwnerAsWritten(t *testing.T) {
	policy := parse(t, `{"owner":"Abrosimov","repositories":{}}`)

	if policy.Owner != "Abrosimov" {
		t.Errorf("Owner = %q, want %q", policy.Owner, "Abrosimov")
	}
}

func TestParseRejectsAMalformedPolicy(t *testing.T) {
	repositories := `"alpha":` + offRepository()
	tests := []struct {
		name     string
		document string
		reason   string
	}{
		{"empty input", ``, "EOF"},
		{"null", `null`, "null instead of an object"},
		{"an array", `[]`, "cannot unmarshal array"},
		{"a string", `"abrosimov"`, "cannot unmarshal string"},
		{"owner missing", `{"repositories":{` + repositories + `}}`, "owner is missing or empty"},
		{"owner null", `{"owner":null,"repositories":{` + repositories + `}}`, "owner is missing or empty"},
		{"owner empty", `{"owner":"","repositories":{` + repositories + `}}`, "owner is missing or empty"},
		{"owner blank", `{"owner":"  ","repositories":{` + repositories + `}}`, "owner is missing or empty"},
		{"owner a number", `{"owner":7,"repositories":{` + repositories + `}}`, "cannot unmarshal number"},
		{"repositories missing", `{"owner":"abrosimov"}`, "repositories is missing or null"},
		{"repositories null", `{"owner":"abrosimov","repositories":null}`, "repositories is missing or null"},
		{"repositories an array", `{"owner":"abrosimov","repositories":[]}`, "cannot unmarshal array"},
		{"empty object", `{}`, "owner is missing or empty"},
		{"unknown top-level field", `{"owner":"abrosimov","repositories":{},"extra":1}`, `unknown field "extra"`},
		{"unknown repository field", policyOf(`"alpha":{"stage":"off","profile":"taskfile","runner":"r","extra":1}`), `unknown field "extra"`},
		{"trailing bracket", policyOf(repositories) + `]`, "data after the policy object"},
		{"second object", policyOf(repositories) + policyOf(repositories), "data after the policy object"},
		{"trailing null", policyOf(repositories) + `null`, "data after the policy object"},
		{"trailing garbage", policyOf(repositories) + ` garbage`, "data after the policy object"},
		{"unterminated", `{"owner":"abrosimov","repositories":{`, "unexpected EOF"},
		{"repository null", policyOf(`"alpha":null`), "unknown stage"},
		{"repository a string", policyOf(`"alpha":"off"`), "cannot unmarshal string"},
		{"stage missing", policyOf(`"alpha":{"profile":"taskfile","runner":"r"}`), "unknown stage"},
		{"stage unknown", policyOf(`"alpha":` + repository("always", "taskfile", "r")), `unknown stage "always"`},
		{"stage in capitals", policyOf(`"alpha":` + repository("Strict", "taskfile", "r")), `unknown stage "Strict"`},
		{"stage padded", policyOf(`"alpha":` + repository(" off", "taskfile", "r")), `unknown stage " off"`},
		{"profile missing", policyOf(`"alpha":{"stage":"off","runner":"r"}`), "unknown profile"},
		{"profile unknown", policyOf(`"alpha":` + repository("off", "gradle", "r")), `unknown profile "gradle"`},
		{"profile in capitals", policyOf(`"alpha":` + repository("off", "Taskfile", "r")), `unknown profile "Taskfile"`},
		{"runner missing", policyOf(`"alpha":{"stage":"off","profile":"taskfile"}`), "runner is missing or empty"},
		{"runner empty", policyOf(`"alpha":` + repository("off", "taskfile", "")), "runner is missing or empty"},
		{"runner blank", policyOf(`"alpha":` + repository("off", "taskfile", "  ")), "runner is missing or empty"},
		{"name is a dot", policyOf(`".":` + offRepository()), `"." is not a repository name`},
		{"name is two dots", policyOf(`"..":` + offRepository()), `".." is not a repository name`},
		{"name holds a slash", policyOf(`"a/b":` + offRepository()), `"a/b" is not a repository name`},
		{"name is a traversal", policyOf(`"../x":` + offRepository()), `"../x" is not a repository name`},
		{"name is empty", policyOf(`"":` + offRepository()), `"" is not a repository name`},
		{"name holds a space", policyOf(`"a b":` + offRepository()), `"a b" is not a repository name`},
		{"name holds a newline", policyOf(`"a\nb":` + offRepository()), "is not a repository name"},
		{"name is not ASCII", policyOf(`"dépôt":` + offRepository()), "is not a repository name"},
		{"names differ only in case", policyOf(`"Repo":` + offRepository() + `,"repo":` + offRepository()), "differ only in case"},
		{"names differ only in case, three apart", policyOf(
			`"a":` + offRepository() + `,"b":` + offRepository() + `,"REPO":` + offRepository() + `,"Repo":` + offRepository()),
			"differ only in case"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, err := cipolicy.Parse(strings.NewReader(tt.document))

			if !errors.Is(err, cipolicy.ErrMalformed) {
				t.Fatalf("Parse error = %v, want ErrMalformed", err)
			}
			if !strings.Contains(err.Error(), tt.reason) {
				t.Errorf("Parse error = %q, want it to contain %q", err, tt.reason)
			}
			if policy != nil {
				t.Errorf("Parse returned %+v with the error", policy)
			}
		})
	}
}

func TestParseNamesTheCollidingRepositoriesAndTheUnknownValue(t *testing.T) {
	_, err := cipolicy.Parse(strings.NewReader(policyOf(`"Repo":` + offRepository() + `,"repo":` + offRepository())))

	if err == nil || !strings.Contains(err.Error(), `"Repo"`) || !strings.Contains(err.Error(), `"repo"`) {
		t.Errorf("error = %v, want both spellings named", err)
	}
	_, err = cipolicy.Parse(strings.NewReader(policyOf(`"alpha":` + repository("always", "taskfile", "r"))))
	if !errors.Is(err, fleetpolicy.ErrUnknownStage) || !strings.Contains(err.Error(), "repository alpha") {
		t.Errorf("error = %v, want ErrUnknownStage naming repository alpha", err)
	}
	_, err = cipolicy.Parse(strings.NewReader(policyOf(`"alpha":` + repository("off", "gradle", "r"))))
	if !errors.Is(err, fleetpolicy.ErrUnknownProfile) || !strings.Contains(err.Error(), "repository alpha") {
		t.Errorf("error = %v, want ErrUnknownProfile naming repository alpha", err)
	}
}

func TestParseBoundsTheSizeOfTheInput(t *testing.T) {
	document := policyOf(`"alpha":` + offRepository())
	padded := func(size int) string { return document + strings.Repeat(" ", size-len(document)) }

	t.Run("exactly 1 MiB is read", func(t *testing.T) {
		parse(t, padded(maxBytes))
	})

	t.Run("one byte more is refused", func(t *testing.T) {
		_, err := cipolicy.Parse(strings.NewReader(padded(maxBytes + 1)))

		if !errors.Is(err, cipolicy.ErrMalformed) || !strings.Contains(err.Error(), "larger than") {
			t.Errorf("error = %v, want ErrMalformed saying the input is too large", err)
		}
	})

	t.Run("a stream with no end is cut off", func(t *testing.T) {
		_, err := cipolicy.Parse(io.MultiReader(strings.NewReader(document), infiniteSpaces{}))

		if !errors.Is(err, cipolicy.ErrMalformed) || !strings.Contains(err.Error(), "larger than") {
			t.Errorf("error = %v, want ErrMalformed saying the input is too large", err)
		}
	})
}

func TestParseReportsAFailingReaderApartFromAMalformedPolicy(t *testing.T) {
	_, err := cipolicy.Parse(io.MultiReader(strings.NewReader(`{"owner":`), iotest.ErrReader(errBoom)))

	if !errors.Is(err, errBoom) || errors.Is(err, cipolicy.ErrMalformed) {
		t.Errorf("error = %v, want the reader's error and not ErrMalformed", err)
	}
}

func TestReadParsesTheFileAndNamesItOnFailure(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
		return path
	}

	t.Run("a valid file", func(t *testing.T) {
		policy, err := cipolicy.Read(write("valid.json", pretty))

		if err != nil || policy.Owner != testOwner {
			t.Errorf("Read = %+v, %v; want the policy of %s", policy, err, testOwner)
		}
	})

	t.Run("a missing file", func(t *testing.T) {
		missing := filepath.Join(dir, "missing.json")

		policy, err := cipolicy.Read(missing)

		if !errors.Is(err, fs.ErrNotExist) || policy != nil {
			t.Errorf("Read = %+v, %v; want fs.ErrNotExist and no policy", policy, err)
		}
	})

	t.Run("a malformed file", func(t *testing.T) {
		path := write("malformed.json", `{"owner":"abrosimov"}`)

		policy, err := cipolicy.Read(path)

		if !errors.Is(err, cipolicy.ErrMalformed) || policy != nil {
			t.Fatalf("Read = %+v, %v; want ErrMalformed and no policy", policy, err)
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("error = %q, want it to name %s", err, path)
		}
	})

	t.Run("an empty file", func(t *testing.T) {
		_, err := cipolicy.Read(write("empty.json", ""))

		if !errors.Is(err, cipolicy.ErrMalformed) {
			t.Errorf("error = %v, want ErrMalformed", err)
		}
	})

	t.Run("a directory", func(t *testing.T) {
		policy, err := cipolicy.Read(dir)

		if err == nil || policy != nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("Read = %+v, %v; want an error naming %s", policy, err, dir)
		}
	})
}

func TestCheckOwnerIgnoresCaseAndRejectsAnotherOwner(t *testing.T) {
	policy := parse(t, `{"owner":"Abrosimov","repositories":{}}`)
	tests := []struct {
		owner    string
		mismatch bool
	}{
		{"Abrosimov", false},
		{"abrosimov", false},
		{"ABROSIMOV", false},
		{"abrosimov-tech", true},
		{"abrosimo", true},
		{"someone-else", true},
		{"", true},
	}
	for _, tt := range tests {
		t.Run("owner "+tt.owner, func(t *testing.T) {
			err := policy.CheckOwner(tt.owner)

			if got := errors.Is(err, cipolicy.ErrOwnerMismatch); got != tt.mismatch {
				t.Fatalf("CheckOwner(%q) = %v, want a mismatch: %t", tt.owner, err, tt.mismatch)
			}
			if tt.mismatch && !strings.Contains(err.Error(), "Abrosimov") {
				t.Errorf("error = %q, want it to name the policy's owner", err)
			}
		})
	}
}

func TestEntriesAreSortedByNameWhateverTheOrderOfTheDocument(t *testing.T) {
	document := policyOf(strings.Join([]string{
		`"zeta":` + offRepository(), `"beta.2":` + offRepository(), `"alpha":` + offRepository(),
		`"beta-1":` + offRepository(), `"alpha2":` + offRepository(),
	}, ","))
	want := []string{"alpha", "alpha2", "beta-1", "beta.2", "zeta"}

	for range 20 {
		if got := names(entriesOf(t, document)); !slices.Equal(got, want) {
			t.Fatalf("entries = %v, want %v", got, want)
		}
	}
}

func TestEntriesAtTheOffStageHaveNoBaselineAndKeepTheirSettings(t *testing.T) {
	entries := entriesOf(t, policyOf(`"Alpha":`+repository("off", "taskfile", "my-runner")))

	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Baseline != nil {
		t.Errorf("Baseline = %+v, want nil at the off stage", entry.Baseline)
	}
	if want := (cipolicy.Setting{Stage: fleetpolicy.StageOff, Profile: "taskfile", Runner: "my-runner"}); entry.Setting != want {
		t.Errorf("Setting = %+v, want %+v", entry.Setting, want)
	}
	if entry.Name != "Alpha" {
		t.Errorf("Name = %q, want the name as written", entry.Name)
	}
}

func TestEntriesOfAnEmptyPolicyAreEmpty(t *testing.T) {
	entries := entriesOf(t, policyOf(``))

	if len(entries) != 0 {
		t.Errorf("entries = %v, want none", entries)
	}
}

func TestEntriesRefuseTheCommittedPlaceholderImageAboveTheOffStage(t *testing.T) {
	for _, stage := range []string{"synced", "gated", "strict"} {
		t.Run(stage, func(t *testing.T) {
			policy := parse(t, policyOf(`"a":`+offRepository()+`,"b":`+repository(stage, "taskfile", "my-runner")))

			entries, err := policy.Entries()

			if !errors.Is(err, fleet.ErrPlaceholderImage) {
				t.Fatalf("Entries error = %v, want ErrPlaceholderImage", err)
			}
			if entries != nil {
				t.Errorf("Entries returned %v with the error", entries)
			}
			if !strings.Contains(err.Error(), "abrosimov/b") {
				t.Errorf("error = %q, want it to name abrosimov/b", err)
			}
		})
	}
}

func TestEntriesRenderInNameOrderSoTheFirstFailingRepositoryIsNamed(t *testing.T) {
	policy := parse(t, policyOf(`"c":`+repository("strict", "taskfile", "r")+`,"b":`+repository("gated", "taskfile", "r")))

	for range 20 {
		_, err := policy.Entries()

		if err == nil || !strings.Contains(err.Error(), "abrosimov/b") || strings.Contains(err.Error(), "abrosimov/c") {
			t.Fatalf("Entries error = %v, want it to name abrosimov/b only", err)
		}
	}
}

func TestEntriesRefuseARunnerLabelTheRenderingRejects(t *testing.T) {
	policy := parse(t, policyOf(`"a":`+repository("synced", "taskfile", "not a label!")))

	_, err := policy.Entries()

	if !errors.Is(err, fleet.ErrInvalidRunner) {
		t.Errorf("Entries error = %v, want ErrInvalidRunner", err)
	}
}

func TestFindIgnoresCase(t *testing.T) {
	entries := entriesOf(t, policyOf(`"Alpha":`+offRepository()+`,"beta":`+offRepository()))
	tests := []struct {
		query string
		want  string
		found bool
	}{
		{"Alpha", "Alpha", true},
		{"alpha", "Alpha", true},
		{"ALPHA", "Alpha", true},
		{"BETA", "beta", true},
		{"alph", "", false},
		{"alpha ", "", false},
		{"gamma", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		t.Run("query "+tt.query, func(t *testing.T) {
			entry, found := entries.Find(tt.query)

			if found != tt.found {
				t.Fatalf("Find(%q) found = %t, want %t", tt.query, found, tt.found)
			}
			if found && entry.Name != tt.want {
				t.Errorf("Find(%q) = %q, want %q", tt.query, entry.Name, tt.want)
			}
			if !found && entry != nil {
				t.Errorf("Find(%q) = %+v with found false, want nil", tt.query, entry)
			}
		})
	}
}

func TestFindOnNoEntriesFindsNothing(t *testing.T) {
	var entries cipolicy.Entries

	entry, found := entries.Find("alpha")

	if found || entry != nil {
		t.Errorf("Find = %+v, %t; want nothing", entry, found)
	}
}
