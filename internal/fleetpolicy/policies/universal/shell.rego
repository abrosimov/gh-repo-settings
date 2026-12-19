# Every run step uses the runner's default shell, so no workflow, job or step names one.
package fleet.universal

violation contains v if {
	some workflow in input.workflows
	shell := workflow.default_shell
	v := {
		"rule": "shell",
		"file": workflow.file,
		"line": shell.line,
		"message": sprintf("defaults.run.shell is set to %q: remove it, run steps use the runner's default shell", [shell.value]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	shell := job.default_shell
	v := {
		"rule": "shell",
		"file": workflow.file,
		"line": shell.line,
		"message": sprintf("job %q sets defaults.run.shell to %q: remove it, run steps use the runner's default shell", [job.id, shell.value]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
	shell := step.shell
	v := {
		"rule": "shell",
		"file": workflow.file,
		"line": shell.line,
		"message": sprintf("a step of job %q sets shell to %q: remove it, run steps use the runner's default shell", [job.id, shell.value]),
	}
}
