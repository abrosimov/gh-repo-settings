locals {
  # What keys off visibility follows what GitHub reports, not
  # enforced_visibility: the API refuses secret scanning on a repository
  # that is still private, and the provider sends security_and_analysis
  # before it changes the visibility. A repository made public by
  # enforced_visibility gains them on the apply after.
  is_public = var.visibility == "public"

  # The self-hosted Renovate runner, configured in another repository,
  # autodiscovers by this topic: renaming it here without renaming it there
  # silently drops every repository from Renovate.
  renovate_topic = "managed-by-renovate"

  renovate_enabled = local.is_public || var.renovate_private

  # The topics GitHub reports, with the Renovate topic present exactly when
  # renovate_enabled is. Every other topic is read back from GitHub on each
  # plan, so it stays whatever was set there.
  topics = concat(
    [for topic in var.topics : topic if topic != local.renovate_topic],
    local.renovate_enabled ? [local.renovate_topic] : [],
  )
}

# Policy only. Identity and presentation — description, topics, visibility,
# whether it is a template — are set when OpenTofu creates the repository
# and stay with whoever edits them on GitHub afterwards, so the baseline
# flips a repository's visibility only where enforced_visibility asks it to.
# The other exception is the Renovate topic, which is policy and follows the
# visibility, or renovate_private, on every plan. Every
# repository must survive any mistake in this configuration: prevent_destroy
# stops the plan, archive_on_destroy is the second line.
resource "github_repository" "this" {
  name = var.name
  # Not in ignore_changes, which cannot differ per repository: without
  # enforced_visibility this is the visibility GitHub reports, so the plan
  # never changes it.
  visibility  = coalesce(var.enforced_visibility, var.visibility)
  description = var.description
  topics      = local.topics
  is_template = var.is_template

  # A created repository gets an initial commit, so it has a branch for
  # github_branch_default to make master. Generating from a template makes
  # that commit instead, signed by GitHub, and the provider ignores this.
  auto_init = true

  dynamic "template" {
    for_each = var.template == null ? [] : [var.template]

    content {
      owner                = template.value.owner
      repository           = template.value.repository
      include_all_branches = false
    }
  }

  has_issues   = true
  has_wiki     = false
  has_projects = false

  # Merge commits only: they keep a branch's commits, and the trailers agents
  # leave on them, reachable from the default branch. Squash would collapse
  # them. Rebase is off because GitHub cannot sign the commits it rewrites,
  # which required_signatures in the ruleset would then refuse.
  allow_merge_commit   = true
  merge_commit_title   = "PR_TITLE"
  merge_commit_message = "PR_BODY"
  allow_squash_merge   = false
  allow_rebase_merge   = false

  allow_auto_merge       = true
  allow_update_branch    = true
  delete_branch_on_merge = true

  archive_on_destroy = true

  # Secret scanning and push protection are free on public repositories
  # only; on a private one they need a paid licence and the API rejects
  # them, so the block exists for public repositories alone.
  dynamic "security_and_analysis" {
    for_each = local.is_public ? [1] : []

    content {
      secret_scanning {
        status = "enabled"
      }

      secret_scanning_push_protection {
        status = "enabled"
      }
    }
  }

  lifecycle {
    prevent_destroy = true

    ignore_changes = [
      description,
      homepage_url,
      private,
      is_template,
      template,
      pages,
      archived,
      has_discussions,
      has_downloads,
      auto_init,
      gitignore_template,
      license_template,
      vulnerability_alerts,
    ]
  }
}

# An empty repository has no branch to make the default; its first push
# decides, so push master first.
resource "github_branch_default" "this" {
  count = var.current_branch == "" ? 0 : 1

  repository = github_repository.this.name
  branch     = var.default_branch

  # The provider renames only when the current default differs, so on a
  # repository already on master this is a no-op.
  rename          = true
  wait_for_rename = true
}

# Renovate reads the alerts to raise its security pull requests, so the
# alerts are on everywhere and Dependabot's own security pull requests are
# off: two bots proposing the same fix is noise.
resource "github_repository_vulnerability_alerts" "this" {
  repository = github_repository.this.name
  enabled    = true
}

resource "github_repository_dependabot_security_updates" "this" {
  repository = github_repository.this.name
  enabled    = false

  depends_on = [github_repository_vulnerability_alerts.this]
}
