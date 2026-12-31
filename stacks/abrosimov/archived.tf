# Repositories archived by OpenTofu, by the name they are kept under. An
# entry whose repository still has another name declares it as renamed_from
# until the apply that renames it; see the README.
locals {
  archived_repositories = {
    "kadmos-legacy" = { renamed_from = "kadmos" }
  }

  # Discovery still finds a repository, under either name, until the apply
  # that archives it.
  archiving_names = toset(flatten([
    for name, repo in local.archived_repositories : compact([name, try(repo.renamed_from, null)])
  ]))
}

# Name and archived only: an archived repository is read-only, so everything
# else stays as it was when it was archived.
resource "github_repository" "archived" {
  for_each = local.archived_repositories

  name               = each.key
  archived           = true
  archive_on_destroy = true

  lifecycle {
    prevent_destroy = true

    ignore_changes = [
      description,
      homepage_url,
      private,
      visibility,
      topics,
      is_template,
      template,
      pages,
      has_issues,
      has_wiki,
      has_projects,
      has_discussions,
      has_downloads,
      allow_merge_commit,
      allow_squash_merge,
      allow_rebase_merge,
      allow_auto_merge,
      allow_update_branch,
      allow_forking,
      merge_commit_title,
      merge_commit_message,
      squash_merge_commit_title,
      squash_merge_commit_message,
      delete_branch_on_merge,
      web_commit_signoff_required,
      security_and_analysis,
      auto_init,
      gitignore_template,
      license_template,
      vulnerability_alerts,
    ]
  }
}

# Carries kadmos over instead of destroying it. It must go before a new
# kadmos is declared: OpenTofu refuses a move from an address still in use.
moved {
  from = module.repo["kadmos"].github_repository.this
  to   = github_repository.archived["kadmos-legacy"]
}
