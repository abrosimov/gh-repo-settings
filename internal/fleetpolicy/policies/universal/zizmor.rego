# zizmor suppressions live centrally, never in the repository: no configuration file zizmor would
# discover and no ignore comment in a workflow.
package fleet.universal

zizmor_configs := {"zizmor.yml", "zizmor.yaml", ".github/zizmor.yml", ".github/zizmor.yaml"}

violation contains v if {
	some file in input.files
	file in zizmor_configs
	v := {
		"rule": "zizmor-suppression",
		"file": file,
		"line": 0,
		"message": "a zizmor configuration in the repository can suppress findings: remove it, suppressions live in the fleet configuration",
	}
}

violation contains v if {
	some workflow in input.workflows
	some comment in workflow.comments
	regex.match(`zizmor:\s*ignore`, comment.text)
	v := {
		"rule": "zizmor-suppression",
		"file": workflow.file,
		"line": comment.line,
		"message": "a zizmor: ignore comment suppresses findings: remove it, suppressions live in the fleet configuration",
	}
}
