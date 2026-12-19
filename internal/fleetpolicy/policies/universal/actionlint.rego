# Every actionlint finding, with the repository's runner label known to actionlint.
package fleet.universal

violation contains v if {
	some finding in input.lint
	v := {
		"rule": "actionlint",
		"file": finding.file,
		"line": finding.line,
		"message": sprintf("%s [%s]", [finding.message, finding.kind]),
	}
}
