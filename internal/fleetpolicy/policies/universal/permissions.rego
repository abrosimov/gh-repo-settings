# Write permissions only where data.fleet.allowlist.write_permissions names the repository, workflow,
# job and scope. An absent permissions key falls back to the repository default, which is read.
package fleet.universal

violation contains v if {
	some workflow in input.workflows
	workflow.permissions.all == "write-all"
	v := {
		"rule": "write-permissions",
		"file": workflow.file,
		"line": workflow.permissions.line,
		"message": "permissions: write-all grants every scope: declare the scopes each job needs on that job",
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	job.permissions.all == "write-all"
	v := {
		"rule": "write-permissions",
		"file": workflow.file,
		"line": job.permissions.line,
		"message": sprintf("job %q has permissions: write-all, which grants every scope: declare only the scopes it needs", [job.id]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some scope in workflow.permissions.scopes
	scope.access == "write"
	v := {
		"rule": "write-permissions",
		"file": workflow.file,
		"line": scope.line,
		"message": sprintf("%s: write is granted to every job of the workflow: declare it on the job that needs it", [scope.name]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	some scope in job.permissions.scopes
	scope.access == "write"
	not write_allowed(workflow.file, job.id, scope.name)
	v := {
		"rule": "write-permissions",
		"file": workflow.file,
		"line": scope.line,
		"message": sprintf("job %q has %s: write, which the fleet allowlist does not grant it", [job.id, scope.name]),
	}
}

write_allowed(file, job, scope) if {
	some entry in data.fleet.allowlist.write_permissions
	entry.repository == input.name
	entry.workflow == file
	entry.job == job
	entry.scope == scope
}
