# The fleet CI policy: how far it reaches into each repository. An entry of
# declared_repositories overrides any of these with ci_stage, ci_profile and
# ci_runner.
#
#   off     nothing
#   synced  workflow-sync keeps .github/workflows/baseline.yml equal to the
#           rendering of fleet/baseline.yml.tmpl; repo-conformance reports the
#           workflow rules without failing
#   gated   the check baseline is required as well, and the workflow rules
#           that hold for every toolchain fail the conformance check
#   strict  the toolchain rules of the profile fail it too
#
# A repository moves from synced to gated only after the pull request adding
# baseline.yml has merged: an open pull request without the file never reports
# the check and would never merge.
locals {
  fleet_ci = {
    stage   = "off"
    profile = "taskfile"
    runner  = "ubuntu-26.04"
  }

  ci_profiles = ["taskfile"]
}

resource "terraform_data" "ci_policy" {
  lifecycle {
    precondition {
      condition     = alltrue([for name, repo in local.repositories : contains(local.ci_profiles, repo.ci_profile)])
      error_message = "Entries with an unknown ci_profile: ${join(", ", sort([for name, repo in local.repositories : name if !contains(local.ci_profiles, repo.ci_profile)]))}. Known profiles: ${join(", ", local.ci_profiles)}."
    }

    precondition {
      condition     = alltrue([for name, repo in local.repositories : trimspace(repo.ci_runner) != ""])
      error_message = "Entries with an empty ci_runner: ${join(", ", sort([for name, repo in local.repositories : name if trimspace(repo.ci_runner) == ""]))}."
    }
  }
}

# Read by repo-conformance and workflow-sync from the plan, so the stages,
# profiles and runner labels have one source: this stack.
output "ci_policy" {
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
