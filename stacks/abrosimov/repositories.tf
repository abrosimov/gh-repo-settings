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
  # Stack-wide switch for GitHub Actions. One repository is switched against
  # it with actions_enabled in its entry below.
  actions_enabled = true

  # Stack-wide default for the CI gate. A repository is gated only when its
  # entry says so, and it says so only once its CI on pull requests reports
  # required after jobs that do real work and every action it uses is
  # pinned. A gate with nothing in front of it checks nothing, and a gate no
  # workflow reports blocks every merge.
  ci_gated = false

  # On since every action used by a workflow of a repository with Actions on is
  # pinned. A repository switched on later must have its actions pinned first: an
  # action referenced by tag stops its workflow from starting at all.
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
  # creation only; afterwards they are presentation and stay with GitHub.
  # actions_enabled and ci_gated are policy and apply on every plan. Renovate
  # is no entry's choice: it covers a repository exactly when it is public.
  #
  #   "new-service" = {
  #     visibility      = "private" # required to create
  #     description     = "…"
  #     topics          = ["go"]    # optional
  #     is_template     = false     # optional
  #     template        = null      # optional: an empty repository instead
  #     actions_enabled = false     # optional: overrides the stack-wide switch
  #     ci_gated        = true      # optional: overrides the stack-wide default
  #     required_checks = ["CI"]    # optional: until the CI exposes required
  #     actions_push_bypass = true  # optional: its workflows push to the default branch past every rule
  #                                 # with a deploy key from the secret DEFAULT_BRANCH_PUSH_KEY
  #     owner_push_bypass = true    # optional: the owner pushes to the default branch past every rule
  #   }
  declared_repositories = {
    # GitHub reads default community health files only from a public .github.
    ".github" = {
      visibility  = "public"
      description = "Default issue and pull request templates and community health files for every repository of abrosimov"
      ci_gated    = true
    }
    "2026-june-ai-ideas-synthesis" = {}
    "agents-hooks-guard"           = {}
    "aletheia"                     = {}
    "apme" = {
      ci_gated = true
    }
    "arche-go" = {
      ci_gated = true
    }
    "arche-py" = {}
    "autarkeia" = {
      visibility = "private"
      ci_gated   = true
    }
    "cv" = {}
    "daidalos" = {
      ci_gated = true
    }
    "devbox-setup" = {
      ci_gated = true
    }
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
    "fpf-to-obsidian-vault-converter" = {}
    "gh-repo-settings" = {
      visibility  = "public"
      description = "Unified GitHub repository and organisation settings for abrosimov and abrosimov-tech, managed with OpenTofu"
      ci_gated    = true
    }
    "go-devtools" = {}
    "go-kdl2" = {
      ci_gated = true
    }
    "go-provider" = {}
    "grpcApp"     = {}
    # Written to only by goreleaser in the repositories whose casks it holds,
    # so it needs none of the template's CI.
    "homebrew-tap" = {
      visibility  = "public"
      description = "Homebrew tap for abrosimov's command-line tools"
      template    = null
    }
    "kadmos"                  = {}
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
      ci_gated            = true
      actions_push_bypass = true
    }
    "personal-iwe-template" = {}
    "pfs" = {
      visibility  = "private"
      description = "Personal finance system: budgeting and tracking of equity and assets"
    }
    "pinax" = {
      ci_gated = true
    }
    "politeia" = {
      ci_gated = true
    }
    "proj" = {
      ci_gated = true
    }
    "protheke" = {
      visibility = "private"
    }
    "renovate-config" = {
      ci_gated = true
    }
    "repo-template" = {
      visibility  = "public"
      description = "Starting point for new repositories: pinned Renovate preset, CI with the required check, Apache-2.0"
      is_template = true
      template    = null
      ci_gated    = true
    }
    # required-tofu reports from its own workflow, for the OpenTofu
    # configuration under tofu/, outside required.
    "setup_lab" = {
      ci_gated        = true
      required_checks = ["required", "required-tofu"]
    }
    "tamias" = {
      ci_gated = true
    }
    "vddl" = {}
    "warp-and-weft" = {
      ci_gated = true
    }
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
        actions_enabled = try(repo.actions_enabled, local.actions_enabled)
        ci_gated        = try(repo.ci_gated, local.ci_gated)
        required_checks = try(repo.required_checks, ["required"])
        # Off unless a workflow must commit to the default branch itself.
        actions_push_bypass = try(repo.actions_push_bypass, false)
        # Off unless a tool on the owner's machine pushes to it unattended.
        owner_push_bypass = try(repo.owner_push_bypass, false)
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

  actions_enabled      = each.value.actions_enabled
  ci_gated             = each.value.ci_gated
  required_checks      = each.value.required_checks
  actions_push_bypass  = each.value.actions_push_bypass
  owner_push_bypass    = each.value.owner_push_bypass
  actions_required     = each.key == local.delivery_repository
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
