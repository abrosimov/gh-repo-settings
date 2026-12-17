locals {
  # integration_id of the GitHub Actions app, so a status of the same name
  # posted by anything else cannot satisfy the check.
  github_actions_integration_id = 15368

  # Built-in repository role id of Admin.
  admin_repository_role_id = 5
}

resource "github_repository_ruleset" "baseline" {
  name        = "baseline"
  repository  = github_repository.this.name
  target      = "branch"
  enforcement = "active"

  conditions {
    ref_name {
      include = ["~DEFAULT_BRANCH"]
      exclude = []
    }
  }

  # The owner may merge a pull request past the rules (unsigned commits, a
  # red check) but cannot push to the default branch directly, so every
  # change reaches it through a pull request and its CI. This is the only
  # ruleset on a default branch: a second one would narrow the merge methods
  # or drop the bypass behind the baseline's back. A repository declaring
  # owner_push_bypass lets the owner push past every rule as well, for a
  # tool that commits to the default branch from the owner's machine.
  bypass_actors {
    actor_id    = local.admin_repository_role_id
    actor_type  = "RepositoryRole"
    bypass_mode = var.owner_push_bypass ? "always" : "pull_request"
  }

  # A workflow that must commit to the default branch after a release, such
  # as one rewriting a checksum that cannot exist before the release does.
  # A deploy key with write access bypasses the ruleset, and the
  # repository's workflows push with the one below, read from the
  # DEFAULT_BRANCH_PUSH_KEY secret. A push with it bypasses every rule,
  # signed commits included, and, unlike a GITHUB_TOKEN push, starts
  # workflow runs. GitHub names no single key here, so any other deploy key
  # with write access bypasses too. The GitHub Actions app cannot take this
  # place: GitHub accepts it as a bypass actor only in an organisation's
  # repository.
  dynamic "bypass_actors" {
    for_each = var.actions_push_bypass ? [1] : []

    content {
      actor_type  = "DeployKey"
      bypass_mode = "always"
    }
  }

  lifecycle {
    precondition {
      condition     = local.actions_enabled
      error_message = "Repository ${var.name} has GitHub Actions off, but every repository is gated: the required check would never report and every merge would block. Remove actions_enabled = false from its entry."
    }
  }

  rules {
    deletion            = true
    non_fast_forward    = true
    required_signatures = true

    pull_request {
      # Zero, so a bot's pull request merges on green checks alone: a solo
      # owner has nobody else to approve it.
      required_approving_review_count = 0
      allowed_merge_methods           = ["merge"]
    }

    # Every repository is gated: a merge waits for its CI, whatever the
    # repository holds. cmd/repo-conformance stops the plan when a
    # repository's default branch carries no run of these checks, because a
    # check no workflow reports would block every merge.
    required_status_checks {
      dynamic "required_check" {
        for_each = var.required_checks

        content {
          context        = required_check.value
          integration_id = local.github_actions_integration_id
        }
      }

      # Off: with it on, every merge leaves each other open pull request
      # behind and re-runs its CI. The trade-off is that two pull requests
      # green on their own can break the branch together; CI on push to
      # the default branch is what catches that.
      strict_required_status_checks_policy = false
    }
  }
}

# The deploy key the bypass above lets push. Its private half is kept in
# the state, which is acceptable only because the state is always
# encrypted (see the encryption block of each stack and encryption/).
resource "tls_private_key" "default_branch_push" {
  count = var.actions_push_bypass ? 1 : 0

  algorithm = "ED25519"
}

resource "github_repository_deploy_key" "default_branch_push" {
  count = var.actions_push_bypass ? 1 : 0

  repository = github_repository.this.name
  title      = "Default branch push (gh-repo-settings)"
  key        = tls_private_key.default_branch_push[0].public_key_openssh
  read_only  = false
}

# The repository's workflows read the key by this name: renaming the
# secret breaks their push.
resource "github_actions_secret" "default_branch_push_key" {
  count = var.actions_push_bypass ? 1 : 0

  repository  = github_repository.this.name
  secret_name = "DEFAULT_BRANCH_PUSH_KEY"
  value       = tls_private_key.default_branch_push[0].private_key_openssh
}
