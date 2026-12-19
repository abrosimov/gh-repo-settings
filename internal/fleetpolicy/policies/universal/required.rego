# The workflow defining the job named required, the check the baseline ruleset requires, runs on every
# pull request into the default branch and on every push to it: a run it skips is a check never reported.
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
	some trigger in workflow.triggers
	trigger.event == "pull_request"
	types := trigger.types
	listed := {t | some t in types.patterns}
	missing := pull_request_types - listed
	count(missing) > 0
	v := {
		"rule": "required-triggers",
		"file": workflow.file,
		"line": types.line,
		"message": sprintf("the pull_request trigger of the workflow defining the required job lists types without %s: a pull request opened, updated or reopened that way never reports the check", [concat(", ", sort(missing))]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	required_job(job)
	some trigger in workflow.triggers
	trigger.event == "pull_request"
	not pull_request_includes(trigger, input.default_branch)
	v := {
		"rule": "required-triggers",
		"file": workflow.file,
		"line": branch_filter_line(trigger),
		"message": sprintf("the pull_request trigger of the workflow defining the required job filters out pull requests into %s", [input.default_branch]),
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

# The activity types a pull_request trigger without types: runs for.
pull_request_types := {"opened", "synchronize", "reopened"}

required_job(job) if job.id == "required"

required_job(job) if job.name == "required"

has_event(workflow, event) if {
	some trigger in workflow.triggers
	trigger.event == event
}

pushes_default_branch(workflow) if {
	some trigger in workflow.triggers
	trigger.event == "push"
	push_includes(trigger, input.default_branch)
}

push_includes(trigger, branch) if branch_filter_includes(trigger, branch)

# A push trigger filtered by tags alone runs for no branch.
push_includes(trigger, _) if {
	not trigger.branches
	not trigger.branches_ignore
	not trigger.tags
	not trigger.tags_ignore
}

# The branch filters of a pull_request trigger match the base branch.
pull_request_includes(trigger, branch) if branch_filter_includes(trigger, branch)

pull_request_includes(trigger, _) if {
	not trigger.branches
	not trigger.branches_ignore
}

branch_filter_line(trigger) := trigger.branches.line if trigger.branches

else := trigger.branches_ignore.line

# GitHub reads branches in order and the last pattern matching a branch decides, a ! pattern excluding it.
branch_filter_includes(trigger, branch) if {
	some i, pattern in trigger.branches.patterns
	not startswith(pattern, "!")
	branch_matches(pattern, branch)
	not excluded_after(trigger.branches.patterns, i, branch)
}

branch_filter_includes(trigger, branch) if {
	not trigger.branches
	trigger.branches_ignore
	not branch_ignored(trigger.branches_ignore.patterns, branch)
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
