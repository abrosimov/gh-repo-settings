locals {
  environment_branches = merge([
    for name, environment in var.environments : {
      for pattern in environment.branches : "${name}:${pattern}" => {
        environment = name
        pattern     = pattern
      }
    }
  ]...)
}

# A job reaches an environment's secrets, and a registry's trusted publisher
# trusts it, only from the branches listed for it.
resource "github_repository_environment" "this" {
  for_each = var.environments

  repository  = github_repository.this.name
  environment = each.key

  deployment_branch_policy {
    protected_branches     = false
    custom_branch_policies = true
  }
}

resource "github_repository_environment_deployment_policy" "this" {
  for_each = local.environment_branches

  repository     = github_repository.this.name
  environment    = github_repository_environment.this[each.value.environment].environment
  branch_pattern = each.value.pattern
}
