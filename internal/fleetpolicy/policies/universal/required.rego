# The workflow defining the job named required, the check the baseline ruleset requires, runs on every
# pull request and on every push to the default branch: a run it skips is a check never reported.
package fleet.universal

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	required_job(job)
	not has_event(workflow, "pull_request")
	v := {
		"rule": "required-triggers",
		"file": workflow.file,
		"line": job.line,
		"message": "the workflow defining the required job does not run on pull_request",
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	required_job(job)
	not pushes_default_branch(workflow)
	v := {
		"rule": "required-triggers",
		"file": workflow.file,
		"line": job.line,
		"message": sprintf("the workflow defining the required job does not run on push to %s", [input.default_branch]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	required_job(job)
	some trigger in workflow.triggers
	trigger.event in {"pull_request", "push"}
	some key, name in {"paths": "paths", "paths_ignore": "paths-ignore"}
	path_filter := trigger[key]
	v := {
		"rule": "required-triggers",
		"file": workflow.file,
		"line": path_filter.line,
		"message": sprintf("the %s trigger of the workflow defining the required job has a %s filter: a change it filters out never reports the check", [trigger.event, name]),
	}
}

required_job(job) if job.id == "required"

required_job(job) if job.name == "required"

has_event(workflow, event) if {
	some trigger in workflow.triggers
	trigger.event == event
}

pushes_default_branch(workflow) if {
	some trigger in workflow.triggers
	trigger.event == "push"
	branch_included(trigger, input.default_branch)
}

# GitHub reads branches in order and the last pattern matching a branch decides, a ! pattern excluding it.
branch_included(trigger, branch) if {
	some i, pattern in trigger.branches.patterns
	not startswith(pattern, "!")
	branch_matches(pattern, branch)
	not excluded_after(trigger.branches.patterns, i, branch)
}

branch_included(trigger, branch) if {
	not trigger.branches
	trigger.branches_ignore
	not branch_ignored(trigger.branches_ignore.patterns, branch)
}

# A push trigger filtered by tags alone runs for no branch.
branch_included(trigger, _) if {
	not trigger.branches
	not trigger.branches_ignore
	not trigger.tags
	not trigger.tags_ignore
}

excluded_after(patterns, i, branch) if {
	some j, pattern in patterns
	j > i
	startswith(pattern, "!")
	branch_matches(substring(pattern, 1, -1), branch)
}

branch_ignored(patterns, branch) if {
	some pattern in patterns
	branch_matches(pattern, branch)
}

branch_matches(pattern, branch) if pattern == branch

branch_matches(pattern, branch) if glob.match(pattern, ["/"], branch)
