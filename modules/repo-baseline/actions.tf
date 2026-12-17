# On everywhere, with no switch: every repository is gated on a check its
# own workflows report.
resource "github_actions_repository_permissions" "this" {
  repository      = github_repository.this.name
  enabled         = true
  allowed_actions = "all"
  # Enforced or left alone, never relaxed: while the stack has not turned
  # it on, a repository that already requires pinning keeps requiring it.
  sha_pinning_required = var.sha_pinning_required ? true : null
}

# Read by default: a workflow that writes declares it in its own
# permissions block, where a reviewer sees it.
resource "github_workflow_repository_permissions" "this" {
  repository                       = github_repository.this.name
  default_workflow_permissions     = "read"
  can_approve_pull_request_reviews = false
}
