# Triggers that run with the base repository's token and secrets on code it does not control.
package fleet.universal

forbidden_triggers := {"pull_request_target", "workflow_run"}

violation contains v if {
	some workflow in input.workflows
	some trigger in workflow.triggers
	trigger.event in forbidden_triggers
	v := {
		"rule": "forbidden-trigger",
		"file": workflow.file,
		"line": trigger.line,
		"message": sprintf("the %s trigger runs with the repository's token on code it does not control: use pull_request or push", [trigger.event]),
	}
}
