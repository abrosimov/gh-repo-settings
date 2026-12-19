# No env block sets BASH_ENV or ENV, files the shell sources before the run step's Task call, and none is
# one expression, which could set them unseen. Env blocks of the workflow, its jobs, their containers and
# steps, and of composite action steps are all checked.
package fleet.toolchain.taskfile

startup_variables := {"BASH_ENV", "ENV"}

env_blocks contains {"file": workflow.file, "owner": "the workflow", "env": block} if {
	some workflow in input.workflows
	block := workflow.env
}

env_blocks contains {"file": workflow.file, "owner": sprintf("job %q", [job.id]), "env": block} if {
	some workflow in input.workflows
	some job in workflow.jobs
	block := job.env
}

env_blocks contains {"file": workflow.file, "owner": sprintf("the container of job %q", [job.id]), "env": block} if {
	some workflow in input.workflows
	some job in workflow.jobs
	block := job.container_env
}

env_blocks contains {"file": workflow.file, "owner": sprintf("a step of job %q", [job.id]), "env": block} if {
	some workflow in input.workflows
	some job in workflow.jobs
	some step in job.steps
	block := step.env
}

env_blocks contains {"file": action.file, "owner": "a step of the composite action", "env": block} if {
	some action in input.actions
	some step in action.steps
	block := step.env
}

violation contains v if {
	some block in env_blocks
	some variable in block.env.vars
	upper(variable.value) in startup_variables
	v := {
		"rule": "shell-env",
		"file": block.file,
		"line": variable.line,
		"message": sprintf("the env of %s sets %s, which names a file the shell runs before the Task call: remove it", [block.owner, variable.value]),
	}
}

violation contains v if {
	some block in env_blocks
	expression := block.env.expression
	v := {
		"rule": "shell-env",
		"file": block.file,
		"line": expression.line,
		"message": sprintf("the env of %s is the expression %s, which could set BASH_ENV or ENV: name each variable", [block.owner, expression.value]),
	}
}
