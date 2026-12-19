# zizmor suppressions live centrally, never in the repository: no configuration file zizmor would
# discover and no ignore comment in a workflow or in any other YAML file under .github, composite actions
# among them.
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
	some file in commented_files
	some comment in file.comments
	regex.match(`zizmor:\s*ignore`, comment.text)
	v := {
		"rule": "zizmor-suppression",
		"file": file.file,
		"line": comment.line,
		"message": "a zizmor: ignore comment suppresses findings: remove it, suppressions live in the fleet configuration",
	}
}

commented_files contains {"file": workflow.file, "comments": workflow.comments} if some workflow in input.workflows

commented_files contains {"file": file.file, "comments": file.comments} if some file in input.yaml_files
