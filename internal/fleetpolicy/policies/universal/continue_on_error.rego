# A failure fails its job and its workflow: continue-on-error is not set anywhere, whatever its value.
package fleet.universal

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	setting := job.continue_on_error
	v := {
		"rule": "continue-on-error",
		"file": workflow.file,
		"line": setting.line,
		"message": sprintf("job %q sets continue-on-error: remove it, a failure must fail the workflow", [job.id]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
	setting := step.continue_on_error
	v := {
		"rule": "continue-on-error",
		"file": workflow.file,
		"line": setting.line,
		"message": sprintf("a step of job %q sets continue-on-error: remove it, a failure must fail the job", [job.id]),
	}
}
