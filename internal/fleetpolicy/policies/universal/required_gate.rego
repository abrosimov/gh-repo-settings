# The job named required is never skipped: a skipped required check counts as passing. Only if: always()
# keeps it from being skipped, and without it a job with needs is skipped whenever one of them fails.
package fleet.universal

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	required_job(job)
	condition := job["if"]
	not always_condition(condition.value)
	v := {
		"rule": "required-gate",
		"file": workflow.file,
		"line": condition.line,
		"message": sprintf("the required job runs only if %s, so it can be skipped and a skipped required check counts as passing: use if: always()", [condition.value]),
	}
}

violation contains v if {
	some workflow in input.workflows
	some job in workflow.jobs
	required_job(job)
	count(job.needs) > 0
	not job["if"]
	v := {
		"rule": "required-gate",
		"file": workflow.file,
		"line": job.line,
		"message": "the required job needs other jobs but has no if: always(): when one of them fails it is skipped, and a skipped required check counts as passing",
	}
}

# GitHub's expression syntax is case-insensitive for function names and allows blanks around the parentheses.
always_condition(condition) if regex.match(`^\s*(?i:always)\s*\(\s*\)\s*$`, condition)

always_condition(condition) if regex.match(`^\s*\$\{\{\s*(?i:always)\s*\(\s*\)\s*\}\}\s*$`, condition)
