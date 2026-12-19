# The fleet CI policy's defaults; an entry of declared_repositories overrides
# them with ci_stage, ci_profile and ci_runner. The stages are described on
# the module's ci_stage variable and in the README.
locals {
  fleet_ci = {
    stage   = "off"
    profile = "taskfile"
    runner  = "ubuntu-26.04"
  }

  ci_profiles = ["taskfile"]
}

# Read by repo-conformance and workflow-sync from the plan, so the stages,
# profiles and runner labels have one source: this stack.
output "ci_policy" {
  precondition {
    condition     = alltrue([for name, repo in local.repositories : contains(local.ci_profiles, repo.ci_profile)])
    error_message = "Entries with an unknown ci_profile: ${join(", ", sort([for name, repo in local.repositories : name if !contains(local.ci_profiles, repo.ci_profile)]))}. Known profiles: ${join(", ", local.ci_profiles)}."
  }

  precondition {
    condition     = alltrue([for name, repo in local.repositories : trimspace(repo.ci_runner) != ""])
    error_message = "Entries with an empty ci_runner: ${join(", ", sort([for name, repo in local.repositories : name if trimspace(repo.ci_runner) == ""]))}."
  }

  value = {
    owner = local.owner
    repositories = {
      for name, repo in local.repositories : name => {
        stage   = repo.ci_stage
        profile = repo.ci_profile
        runner  = repo.ci_runner
      }
    }
  }
}
