# Every run step, of a workflow job or of a composite action under .github, is one call of a Task target:
# task [--dir <dir> | -d <dir>] <target> [NAME=value ...]. Values carry no shell syntax, no expression is
# interpolated into the command, and no custom shell or local action outside .github runs other code.
package fleet.toolchain.taskfile

task_call := "^task( (--dir|-d) [A-Za-z0-9_./-]+)? [A-Za-z0-9_][A-Za-z0-9_:.-]*( [A-Za-z_][A-Za-z0-9_]*=[^\\s;&|<>()$`'\"\\\\]*)*$"

usage := "task [--dir <dir> | -d <dir>] <target> [NAME=value ...]"

# A composite action must name a shell; these run its script as written, a custom one runs a command of its own.
task_shells := {"bash", "sh", "pwsh", "powershell", "cmd"}

checked_steps contains {"file": workflow.file, "owner": sprintf("job %q", [job.id]), "step": step} if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
}

checked_steps contains {"file": action.file, "owner": "the composite action", "step": step} if {
	some action in input.actions
	some step in action.steps
}

violation contains v if {
	some s in checked_steps
	contains(command(s.step), "\n")
	v := {
		"rule": "task-run",
		"file": s.file,
		"line": s.step.run.line,
		"message": sprintf("a run step of %s spans several lines: make it one call, %s", [s.owner, usage]),
	}
}

violation contains v if {
	some s in checked_steps
	cmd := command(s.step)
	not contains(cmd, "\n")
	not regex.match(task_call, cmd)
	v := {
		"rule": "task-run",
		"file": s.file,
		"line": s.step.run.line,
		"message": sprintf("run %q in %s is not one Task call: %s", [cmd, s.owner, usage]),
	}
}

violation contains v if {
	some s in checked_steps
	contains(s.step.run.value, "${{")
	v := {
		"rule": "task-run",
		"file": s.file,
		"line": s.step.run.line,
		"message": sprintf("a run step of %s interpolates ${{ }} into the command: pass the value through env", [s.owner]),
	}
}

violation contains v if {
	some action in input.actions
	some step in action.steps
	step.run
	shell := step.shell
	not shell.value in task_shells
	v := {
		"rule": "task-run",
		"file": action.file,
		"line": shell.line,
		"message": sprintf("a run step of the composite action has shell %q, which runs more than the Task call: use bash", [shell.value]),
	}
}

violation contains v if {
	some s in checked_steps
	local := trim_prefix(s.step.uses, "./")
	local != s.step.uses
	outside_dot_github(local)
	v := {
		"rule": "task-run",
		"file": s.file,
		"line": s.step.line,
		"message": sprintf("a step of %s uses the local action %s outside .github, whose run steps the policy does not read: move it under .github", [s.owner, s.step.uses]),
	}
}

outside_dot_github(path) if not startswith(path, ".github/")

# A parent segment can climb back out of .github after the prefix.
outside_dot_github(path) if ".." in split(path, "/")

# A block scalar ends in a line break; that alone does not make a second line.
command(step) := trim_right(step.run.value, "\n")
