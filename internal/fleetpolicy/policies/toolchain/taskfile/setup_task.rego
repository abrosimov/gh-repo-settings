# Every job that runs a command sets up Task first, with the fleet's action pinned to a commit.
package fleet.toolchain.taskfile

setup_task := `^abrosimov/\.github/\.github/actions/setup-task@[0-9a-f]{40}$`

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	runs := [i | some i, step in job.steps; step.run]
	count(runs) > 0
	first := min(runs)
	not set_up_before(job.steps, first)
	v := {
		"rule": "setup-task",
		"file": workflow.file,
		"line": job.steps[first].line,
		"message": sprintf("job %q runs a command before setting up Task: add a step using abrosimov/.github/.github/actions/setup-task@<commit SHA> before it", [job.id]),
	}
}

set_up_before(steps, first) if {
	some i, step in steps
	i < first
	regex.match(setup_task, step.uses)
}
