# declared_repositories below is the list of repositories this owner has.
# Discovery reads what GitHub has on every plan, only to check the list
# against it and to read the attributes GitHub owns.
data "github_repositories" "owned" {
  query = "user:${local.owner} archived:false"
}

data "github_repository" "owned" {
  for_each = toset(data.github_repositories.owned.names)

  full_name = "${local.owner}/${each.key}"
}

locals {
  # On since every action used by a workflow is pinned: an action referenced
  # by tag stops its workflow from starting at all.
  enforce_sha_pinning = true

  # Every repository OpenTofu creates is generated from this template,
  # unless its entry sets template = null.
  repository_template = {
    owner      = local.owner
    repository = "repo-template"
  }

  # Every repository of this owner, forks aside. A repository on GitHub but
  # not here stops the plan; one here but not on GitHub is created.
  # visibility, description, topics, is_template and template apply at
  # creation only; afterwards they are presentation and stay with GitHub,
  # except a visibility the entry declares with visibility_managed, which
  # applies on every plan. GitHub Actions and the CI gate are no entry's
  # choice: every repository has both. Renovate covers every public repository, and a private one only
  # when its entry declares renovate_private.
  #
  #   "new-service" = {
  #     visibility      = "private" # required to create
  #     visibility_managed = true   # optional: visibility applies on every plan, not at creation only
  #     description     = "…"
  #     topics          = ["go"]    # optional
  #     is_template     = false     # optional
  #     template        = null      # optional: an empty repository instead
  #     required_checks = ["required", "required-x"] # optional: checks beyond required
  #     ci_stage        = "synced"  # optional: off, synced, gated or strict (see ci_policy.tf)
  #     ci_profile      = "taskfile" # optional: the toolchain the workflow rules expect
  #     ci_runner       = "ubuntu-26.04" # optional: runner label of the baseline workflow
  #     actions_push_bypass = true  # optional: its workflows push to the default branch past every rule
  #                                 # with a deploy key from the secret DEFAULT_BRANCH_PUSH_KEY
  #     owner_push_bypass = true    # optional: the owner pushes to the default branch past every rule
  #     renovate_private = true     # optional: Renovate covers it although it is private
  #     tag_rulesets = {            # optional: tag rulesets nobody bypasses, by name
  #       "release-tags" = { include = ["refs/tags/v*"], update = true, deletion = true }
  #     }
  #     environments = {            # optional: deployment environments, by name, and the branches that reach them
  #       "pypi" = { branches = ["master"] }
  #     }
  #   }
  declared_repositories = {
    # GitHub reads default community health files only from a public .github.
    ".github" = {
      visibility  = "public"
      description = "Default issue and pull request templates and community health files for every repository of abrosimov"
    }
    "2026-june-ai-ideas-synthesis" = {}
    "agents-hooks-guard"           = {}
    "aletheia"                     = {}
    "apme"                         = {}
    "arche-go"                     = {}
    "arche-py"                     = {}
    "autarkeia" = {
      visibility = "private"
    }
    "cv" = {}
    "daidalos" = {
      visibility         = "public"
      visibility_managed = true
    }
    "devbox-setup" = {}
    # The weekly drive-backup LaunchAgent on each of the owner's machines
    # commits its archives and pushes them to the default branch unattended.
    "drive" = {
      owner_push_bypass = true
    }
    "ergaleia" = {
      visibility  = "public"
      description = "One command-line tool for the owner's projects, artefacts and AI agent tools"
      topics      = ["go", "cli"]
    }
    # Its release workflow tags release commits no branch contains as Go
    # module versions, which the Go checksum database fixes once fetched,
    # and publishes the Python package from the environment pypi, the one
    # its trusted publisher on PyPI names.
    "ergaleia-proto" = {
      visibility  = "public"
      description = "Protobuf schemas of ergaleia, released as a Go module and a Python package"
      topics      = ["protobuf", "go", "python"]
      tag_rulesets = {
        "release-tags" = {
          include  = ["refs/tags/v*"]
          update   = true
          deletion = true
        }
      }
      environments = {
        "pypi" = { branches = ["master"] }
      }
    }
    "fpf-to-obsidian-vault-converter" = {}
    "gh-repo-settings" = {
      visibility  = "public"
      description = "Unified GitHub repository and organisation settings for abrosimov and abrosimov-tech, managed with OpenTofu"
    }
    "go-kdl2" = {}
    "grpcApp" = {}
    # Written to only by goreleaser in the repositories whose casks it holds;
    # its CI runs brew test-bot on what they publish.
    "homebrew-tap" = {
      visibility  = "public"
      description = "Homebrew tap for abrosimov's command-line tools"
      template    = null
    }
    "llm-orchestrator"        = {}
    "llm-tools-configuration" = {}
    "mechane" = {
      visibility  = "public"
      description = "macOS tweaks, keyboard layouts and small wrappers"
      topics      = ["macos"]
      ci_gated    = true
    }
    "ncp_database"            = {}
    "nomos"                   = {}
    "obsidian-content-plugin" = {}
    "obsidian-notes"          = {}
    "obsidian-tasks-system"   = {}
    # Its release workflow commits the Homebrew formula's checksums to the
    # default branch once the release they describe exists.
    "otelcol-otelbox" = {
      actions_push_bypass = true
    }
    "personal-iwe-template" = {}
    "pfs" = {
      visibility  = "private"
      description = "Personal finance system: budgeting and tracking of equity and assets"
    }
    "pinax"    = {}
    "politeia" = {}
    "proj"     = {}
    "protheke" = {
      visibility = "private"
    }
    "renovate-config" = {}
    "repo-template" = {
      visibility  = "public"
      description = "Starting point for new repositories: pinned Renovate preset, CI with the required check, Apache-2.0"
      is_template = true
      template    = null
    }
    # required-tofu reports from its own workflow, for the OpenTofu
    # configuration under tofu/, outside required.
    "setup_lab" = {
      required_checks  = ["required", "required-tofu"]
      renovate_private = true
    }
    "tamias"                    = {}
    "vddl"                      = {}
    "warp-and-weft"             = {}
    "workbench-design-spec-tmp" = {}
  }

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

  undeclared_repositories = setsubtract(keys(local.discovered_repositories), setunion(keys(local.declared_repositories), local.archiving_names))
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
        # Off unless a workflow must commit to the default branch itself.
        actions_push_bypass = try(repo.actions_push_bypass, false)
        # Off unless a tool on the owner's machine pushes to it unattended.
        owner_push_bypass = try(repo.owner_push_bypass, false)
        renovate_private  = try(repo.renovate_private, false)
        tag_rulesets      = try(repo.tag_rulesets, {})
        environments      = try(repo.environments, {})
        # Null leaves the visibility with GitHub once the repository exists.
        enforced_visibility = try(repo.visibility_managed, false) ? try(repo.visibility, null) : null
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
      error_message = "Repositories on GitHub but not in declared_repositories: ${join(", ", sort(local.undeclared_repositories))}. Add them to stacks/abrosimov/repositories.tf."
    }

    precondition {
      condition     = alltrue([for name in local.repositories_to_create : try(local.declared_repositories[name].visibility, null) != null])
      error_message = "Repositories in declared_repositories but not on GitHub, without a visibility to create them with: ${join(", ", sort([for name in local.repositories_to_create : name if try(local.declared_repositories[name].visibility, null) == null]))}. Declare a visibility to create one, or remove the entry of one that was archived, transferred or deleted (see the README)."
    }

    # Without a visibility, visibility_managed would leave it with GitHub
    # while the entry reads as if it were enforced.
    precondition {
      condition     = alltrue([for name, repo in local.declared_repositories : !try(repo.visibility_managed, false) || try(repo.visibility, null) != null])
      error_message = "Entries declaring visibility_managed without a visibility: ${join(", ", sort([for name, repo in local.declared_repositories : name if try(repo.visibility_managed, false) && try(repo.visibility, null) == null]))}. Declare the visibility the repository must have."
    }

    # The module would ignore the attribute, so a private repository declared
    # with Renovate on would silently stay off.
    precondition {
      condition     = alltrue([for name, repo in local.declared_repositories : try(repo.renovate_enabled, null) == null])
      error_message = "Entries declaring renovate_enabled: ${join(", ", sort([for name, repo in local.declared_repositories : name if try(repo.renovate_enabled, null) != null]))}. Renovate covers every public repository; a private one declares renovate_private = true instead."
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

  required_checks      = each.value.required_checks
  ci_stage             = each.value.ci_stage
  actions_push_bypass  = each.value.actions_push_bypass
  owner_push_bypass    = each.value.owner_push_bypass
  renovate_private     = each.value.renovate_private
  tag_rulesets         = each.value.tag_rulesets
  environments         = each.value.environments
  enforced_visibility  = each.value.enforced_visibility
  sha_pinning_required = local.enforce_sha_pinning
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

# GitHub creates an environment the first time a job names it, so a declared
# environment often exists before its entry does; it is adopted rather than
# created again. Only existing repositories are read: one about to be created
# has no environments yet.
data "github_repository_environments" "declared" {
  for_each = toset([for name, repo in local.repositories : name if length(repo.environments) > 0 && contains(keys(local.discovered_repositories), name)])

  repository = each.key
}

import {
  for_each = merge([
    for name, environments in data.github_repository_environments.declared : {
      for environment in environments.environments : "${name}:${environment.name}" => {
        repository  = name
        environment = environment.name
      }
      if contains(keys(local.repositories[name].environments), environment.name)
    }
  ]...)

  to = module.repo[each.value.repository].github_repository_environment.this[each.value.environment]
  id = each.key
}

# go-core was renamed to arche-go on GitHub; its state follows the new name
# instead of being destroyed and imported again.
moved {
  from = module.repo["go-core"]
  to   = module.repo["arche-go"]
}

# py-core was renamed to arche-py on GitHub, the same way.
moved {
  from = module.repo["py-core"]
  to   = module.repo["arche-py"]
}
