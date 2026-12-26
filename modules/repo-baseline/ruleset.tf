locals {
  # integration_id of the GitHub Actions app, so a status of the same name
  # posted by anything else cannot satisfy the check.
  github_actions_integration_id = 15368

  # Built-in repository role id of Admin.
  admin_repository_role_id = 5

  # The managed workflow .github/workflows/baseline.yml reports this check;
  # it is required once the fleet CI policy gates the repository.
  baseline_check  = "baseline"
  required_checks = contains(["gated", "strict"], var.ci_stage) ? distinct(concat(var.required_checks, [local.baseline_check])) : var.required_checks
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

    # Every repository is gated. cmd/repo-conformance stops the plan when no
    # workflow reports these checks, which would block every merge.
    required_status_checks {
      dynamic "required_check" {
        for_each = local.required_checks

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

# Tags that must never change once pushed, such as Go module versions, which
# the Go checksum database fixes on first fetch. No bypass actor: with one,
# the owner could still move or delete such a tag.
resource "github_repository_ruleset" "tag" {
  for_each = var.tag_rulesets

  name        = each.key
  repository  = github_repository.this.name
  target      = "tag"
  enforcement = "active"

  conditions {
    ref_name {
      include = each.value.include
      exclude = []
    }
  }

  rules {
    update   = each.value.update
    deletion = each.value.deletion
  }
}
