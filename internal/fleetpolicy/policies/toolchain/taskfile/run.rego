# Every run step is one call of a Task target: task [--dir <dir> | -d <dir>] <target> [NAME=value ...].
# Values carry no shell syntax, and no expression is interpolated into the command.
package fleet.toolchain.taskfile

task_call := "^task( (--dir|-d) [A-Za-z0-9_./-]+)? [A-Za-z0-9_][A-Za-z0-9_:.-]*( [A-Za-z_][A-Za-z0-9_]*=[^\\s;&|<>()$`'\"\\\\]*)*$"

usage := "task [--dir <dir> | -d <dir>] <target> [NAME=value ...]"

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
	contains(command(step), "\n")
	v := {
		"rule": "task-run",
		"file": workflow.file,
		"line": step.run.line,
		"message": sprintf("a run step of job %q spans several lines: make it one call, %s", [job.id, usage]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
	cmd := command(step)
	not contains(cmd, "\n")
	not regex.match(task_call, cmd)
	v := {
		"rule": "task-run",
		"file": workflow.file,
		"line": step.run.line,
		"message": sprintf("run %q in job %q is not one Task call: %s", [cmd, job.id, usage]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
	contains(step.run.value, "${{")
	v := {
		"rule": "task-run",
		"file": workflow.file,
		"line": step.run.line,
		"message": sprintf("a run step of job %q interpolates ${{ }} into the command: pass the value through env", [job.id]),
	}
}

# A block scalar ends in a line break; that alone does not make a second line.
command(step) := trim_right(step.run.value, "\n")
