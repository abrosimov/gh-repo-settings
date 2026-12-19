# declared_repositories below is the list of repositories this owner has.
# Discovery reads what GitHub has on every plan, only to check the list
# against it and to read the attributes GitHub owns.
# The organisation's own listing rather than the search the personal stack
# uses: search answers 422 for an organisation with no repositories yet.
data "github_organization" "this" {
  name                  = local.owner
  ignore_archived_repos = true
}

data "github_repository" "owned" {
  for_each = toset([for full_name in data.github_organization.this.repositories : split("/", full_name)[1]])

  full_name = "${local.owner}/${each.key}"
}

locals {
  # No template yet: whether this organisation's token may generate from a
  # template another owner holds is untested. Until then a created
  # repository starts empty, with an initial commit.
  repository_template = null

  # Every repository of this owner, forks aside. A repository on GitHub but
  # not here stops the plan; one here but not on GitHub is created.
  # visibility, description, topics and is_template apply at creation only;
  # afterwards they are presentation and stay with GitHub. GitHub Actions
  # and the CI gate are no entry's choice: every repository has both.
  # Renovate is no entry's choice either: it covers a repository exactly
  # when it is public.
  #
  #   "new-service" = {
  #     visibility      = "private" # required to create
  #     description     = "…"
  #     topics          = ["go"]    # optional
  #     is_template     = false     # optional
  #     required_checks = ["required", "required-x"] # optional: checks beyond required
  #     ci_stage        = "synced"  # optional: off, synced, gated or strict (see ci_policy.tf)
  #     ci_profile      = "taskfile" # optional: the toolchain the workflow rules expect
  #     ci_runner       = "ubuntu-26.04" # optional: runner label of the baseline workflow
  #   }
  declared_repositories = {}

  # Forks follow their upstream's conventions, not this baseline. The search
  # already leaves them out; the filter keeps that true if the query changes.
  discovered_repositories = {
    for name, repo in data.github_repository.owned : name => {
      visibility     = repo.visibility
      description    = repo.description
      topics         = repo.topics
      default_branch = repo.default_branch
    }
    if !repo.fork
  }

  undeclared_repositories = setsubtract(keys(local.discovered_repositories), keys(local.declared_repositories))
  repositories_to_create  = setsubtract(keys(local.declared_repositories), keys(local.discovered_repositories))

  # What GitHub reports wins over the declared presentation once the
  # repository exists; the declared policy always wins.
  repositories = {
    for name, repo in local.declared_repositories : name => merge(
      contains(local.repositories_to_create, name) ? {
        visibility     = try(repo.visibility, null)
        description    = try(repo.description, null)
        topics         = tolist(try(repo.topics, []))
        default_branch = null
      } : local.discovered_repositories[name],
      {
        is_template     = try(repo.is_template, false)
        template        = contains(local.repositories_to_create, name) ? try(repo.template, local.repository_template) : null
        required_checks = try(repo.required_checks, ["required"])
        # The fleet CI policy; ci_policy.tf says what each stage turns on.
        ci_stage   = try(repo.ci_stage, local.fleet_ci.stage)
        ci_profile = try(repo.ci_profile, local.fleet_ci.profile)
        ci_runner  = try(repo.ci_runner, local.fleet_ci.runner)
      },
    )
  }
}

# Holds the checks of the list, against GitHub and against the policy no
# entry may declare, so a mismatch stops the plan in a pull request and in
# the scheduled run on master.
resource "terraform_data" "inventory" {
  lifecycle {
    precondition {
      condition     = length(local.undeclared_repositories) == 0
      error_message = "Repositories on GitHub but not in declared_repositories: ${join(", ", sort(local.undeclared_repositories))}. Add them to stacks/abrosimov-tech/repositories.tf."
    }

    precondition {
      condition     = alltrue([for name in local.repositories_to_create : try(local.declared_repositories[name].visibility, null) != null])
      error_message = "Repositories in declared_repositories but not on GitHub, without a visibility to create them with: ${join(", ", sort([for name in local.repositories_to_create : name if try(local.declared_repositories[name].visibility, null) == null]))}. Declare a visibility to create one, or remove the entry of one that was archived, transferred or deleted (see the README)."
    }

    # The module would ignore the attribute, so a private repository declared
    # with Renovate on would silently stay off.
    precondition {
      condition     = alltrue([for name, repo in local.declared_repositories : try(repo.renovate_enabled, null) == null])
      error_message = "Entries declaring renovate_enabled: ${join(", ", sort([for name, repo in local.declared_repositories : name if try(repo.renovate_enabled, null) != null]))}. Renovate covers a repository exactly when it is public, and a private one cannot be switched on: remove renovate_enabled from these entries."
    }
  }
}

module "repo" {
  source   = "../../modules/repo-baseline"
  for_each = local.repositories

  name           = each.key
  visibility     = each.value.visibility
  description    = each.value.description
  topics         = each.value.topics
  current_branch = each.value.default_branch
  is_template    = each.value.is_template
  template       = each.value.template

  required_checks = each.value.required_checks
  ci_stage        = each.value.ci_stage
}

# Adopts each declared repository that already exists; a no-op for those
# already in state, including the ones OpenTofu created. A repository that
# leaves GitHub (archived, transferred, deleted) must leave the list and the
# state too, see the README.
import {
  for_each = { for name, repo in local.discovered_repositories : name => repo if contains(keys(local.declared_repositories), name) }

  to = module.repo[each.key].github_repository.this
  id = each.key
}
