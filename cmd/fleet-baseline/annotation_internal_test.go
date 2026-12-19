//go:build unit

package main

import (
	"errors"
	"strings"
	"testing"
)

func TestAnnotationWrite(t *testing.T) {
	tests := []struct {
		name string
		a    annotation
		want string
	}{
		{"message only", annotation{level: levelError, message: "boom"}, "::error::boom\n"},
		{"warning", annotation{level: levelWarning, message: "careful"}, "::warning::careful\n"},
		{
			"every property",
			annotation{level: levelError, file: ".github/workflows/ci.yml", line: 7, column: 3, title: "shell", message: "m"},
			"::error file=.github/workflows/ci.yml,line=7,col=3,title=shell::m\n",
		},
		{"line without a column", annotation{level: levelError, file: "a.yml", line: 7, message: "m"}, "::error file=a.yml,line=7::m\n"},
		{"file without a line", annotation{level: levelError, file: "a.yml", message: "m"}, "::error file=a.yml::m\n"},
		{"a column without a line", annotation{level: levelError, file: "a.yml", column: 4, message: "m"}, "::error file=a.yml,col=4::m\n"},
		{"zero line and column are left out", annotation{level: levelError, file: "a.yml", message: "m"}, "::error file=a.yml::m\n"},
		{"negative line is left out", annotation{level: levelError, file: "a.yml", line: -1, message: "m"}, "::error file=a.yml::m\n"},
		{"line and column need a file", annotation{level: levelError, line: 7, column: 3, message: "m"}, "::error::m\n"},
		{"title without a file", annotation{level: levelWarning, title: "taskfile", message: "m"}, "::warning title=taskfile::m\n"},
		{
			"properties escape percent, newline, carriage return, colon and comma",
			annotation{level: levelError, file: "a%b\nc\rd:e,f.yml", title: "t%\n\r:,", message: "m"},
			"::error file=a%25b%0Ac%0Dd%3Ae%2Cf.yml,title=t%25%0A%0D%3A%2C::m\n",
		},
		{
			"the message escapes percent and line breaks only",
			annotation{level: levelError, message: "100% sure\nnext\rthen: a, b"},
			"::error::100%25 sure%0Anext%0Dthen: a, b\n",
		},
		{
			"a property cannot close the command early",
			annotation{level: levelError, file: "a.yml::forged", title: "x,line=1", message: "m"},
			"::error file=a.yml%3A%3Aforged,title=x%2Cline=1::m\n",
		},
		{
			"a message cannot start a second command",
			annotation{level: levelError, message: "ok\n::error::forged"},
			"::error::ok%0A::error::forged\n",
		},
		{"an escaped percent is escaped again", annotation{level: levelError, message: "%0A"}, "::error::%250A\n"},
		{"empty message", annotation{level: levelError}, "::error::\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			if err := tt.a.write(&out); err != nil {
				t.Fatalf("write: %v", err)
			}
			if out.String() != tt.want {
				t.Fatalf("wrote %q, want %q", out.String(), tt.want)
			}
		})
	}
}

func TestAnnotationWriteReportsAWriteFailure(t *testing.T) {
	a := annotation{level: levelError, message: "m"}
	if err := a.write(refusingWriter{}); !errors.Is(err, errWriteRefused) {
		t.Fatalf("error = %v, want the write failure", err)
	}
}
