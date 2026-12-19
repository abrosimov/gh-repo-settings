//go:build unit

package main

import (
	"strings"
	"testing"
)

func TestGate(t *testing.T) {
	tests := []struct {
		name       string
		needs      string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "every job succeeded",
			needs:      `{"gitleaks":{"result":"success"},"policy":{"result":"success"}}`,
			wantCode:   exitAccepted,
			wantStderr: "gate: 2 job(s) succeeded",
		},
		{
			name:       "github's full needs context with outputs",
			needs:      `{"gitleaks":{"result":"success","outputs":{"a":"b"}}}`,
			wantCode:   exitAccepted,
			wantStderr: "gate: 1 job(s) succeeded",
		},
		{
			name:       "a failure names its job",
			needs:      `{"gitleaks":{"result":"success"},"zizmor":{"result":"failure"}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: zizmor (failure)\n",
		},
		{
			name:       "a skipped need is not a success",
			needs:      `{"gitleaks":{"result":"success"},"policy":{"result":"skipped"}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: policy (skipped)\n",
		},
		{
			name:       "a cancelled need",
			needs:      `{"a":{"result":"cancelled"}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: a (cancelled)\n",
		},
		{
			name: "every failing job is named in a stable order",
			needs: `{"zizmor":{"result":"failure"},"actionlint":{"result":"skipped"},` +
				`"policy":{"result":"success"},"gitleaks":{"result":"cancelled"}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: actionlint (skipped), gitleaks (cancelled), zizmor (failure)\n",
		},
		{
			name:       "a need without a result does not pass",
			needs:      `{"a":{}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: a ()\n",
		},
		{
			name:       "a null need does not pass",
			needs:      `{"a":null,"b":{"result":"success"}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: a ()\n",
		},
		{
			name:       "the result is compared exactly",
			needs:      `{"a":{"result":"Success"},"b":{"result":"success "}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: a (Success), b (success )\n",
		},
		{
			name:       "a result with workflow-command syntax is escaped",
			needs:      `{"a":{"result":"x\n::error::forged"}}`,
			wantCode:   exitViolations,
			wantStdout: "::error::Jobs that did not succeed: a (x%0A::error::forged)\n",
		},
		{name: "unset", needs: "", wantCode: exitError, wantStderr: "NEEDS is not set"},
		{name: "empty object", needs: `{}`, wantCode: exitError, wantStderr: "NEEDS names no job"},
		{name: "null", needs: `null`, wantCode: exitError, wantStderr: "NEEDS names no job"},
		{name: "invalid JSON", needs: `{"a":`, wantCode: exitError, wantStderr: "parsing NEEDS"},
		{name: "not an object", needs: `["a"]`, wantCode: exitError, wantStderr: "parsing NEEDS"},
		{name: "a need that is not an object", needs: `{"a":"success"}`, wantCode: exitError, wantStderr: "parsing NEEDS"},
		{name: "a result that is not a string", needs: `{"a":{"result":true}}`, wantCode: exitError, wantStderr: "parsing NEEDS"},
		{name: "plain text", needs: `success`, wantCode: exitError, wantStderr: "parsing NEEDS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, te := execute(t, map[string]string{"NEEDS": tt.needs}, "gate")
			if code != tt.wantCode {
				t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, tt.wantCode, te.stdout, te.stderr)
			}
			if te.stdout.String() != tt.wantStdout {
				t.Fatalf("stdout = %q, want %q", te.stdout, tt.wantStdout)
			}
			if !strings.Contains(te.stderr.String(), tt.wantStderr) {
				t.Fatalf("stderr = %q, want it to contain %q", te.stderr, tt.wantStderr)
			}
		})
	}
}

func TestGateUnsetNeedsIsDistinctFromAnEmptyOne(t *testing.T) {
	_, unset := execute(t, nil, "gate")
	_, empty := execute(t, map[string]string{"NEEDS": "{}"}, "gate")
	if unset.stderr.String() == empty.stderr.String() {
		t.Fatalf("the two failures read the same: %q", unset.stderr)
	}
}

func TestGateFailsWhenItCannotAnnounceTheFailure(t *testing.T) {
	te := newTestEnv(map[string]string{"NEEDS": `{"a":{"result":"failure"}}`})
	te.env.stdout = refusingWriter{}
	if code := runGate(t.Context(), nil, te.env); code == exitAccepted {
		t.Fatalf("a failed job with a broken stdout exits %d", code)
	}
}
