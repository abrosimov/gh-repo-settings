variable "name" {
  description = "Repository name, without the owner. The owner comes from the provider configuration."
  type        = string
}

variable "visibility" {
  description = "Repository visibility as GitHub reports it, or as declared for a repository OpenTofu is about to create. Written only to create the repository; enforced_visibility changes an existing one. Secret scanning, push protection and Renovate follow it: the self-hosted Renovate runner covers the repository when it is public, and when it is private only with renovate_private."
  type        = string

  validation {
    condition     = contains(["public", "private", "internal"], var.visibility)
    error_message = "The visibility must be public, private or internal."
  }
}

variable "enforced_visibility" {
  description = "Visibility the repository must have, applied on every plan and restored after an edit on GitHub; null leaves it with GitHub. Secret scanning, push protection and Renovate follow visibility, what GitHub reports, so a repository this makes public gains them on the next apply."
  type        = string
  default     = null

  validation {
    condition     = contains(["public", "private", "internal"], coalesce(var.enforced_visibility, "public"))
    error_message = "The enforced visibility must be public, private, internal or null."
  }
}

variable "description" {
  description = "Repository description, applied when OpenTofu creates the repository and ignored afterwards."
  type        = string
  default     = null
}

variable "is_template" {
  description = "Whether the repository is a template others are generated from. Applied when OpenTofu creates the repository and ignored afterwards."
  type        = bool
  default     = false
}

variable "template" {
  description = "Template the repository is generated from when OpenTofu creates it, null for an empty repository with an initial commit. Pass it for a repository about to be created only: the provider reports a permanent difference for one that already exists."
  type = object({
    owner      = string
    repository = string
  })
  default = null
}

variable "current_branch" {
  description = "Default branch as GitHub reports it, null for a repository OpenTofu is about to create. An empty repository reports the account's default branch name although it has no branch; when that is already master, setting it is a no-op. An empty string skips the setting."
  type        = string
  default     = null
}

variable "default_branch" {
  description = "Default branch every repository must have; an existing default branch of another name is renamed to it."
  type        = string
  default     = "master"
}

variable "topics" {
  description = "Repository topics as GitHub reports them, or as declared for a repository OpenTofu is about to create, which gets them at creation. Presentation, except managed-by-renovate, the topic the self-hosted Renovate runner discovers repositories by: present on a public repository and on a private one with renovate_private, absent on any other."
  type        = list(string)
  default     = []
  nullable    = false
}

variable "renovate_private" {
  description = "Whether the self-hosted Renovate runner covers this repository although it is private. A public repository is covered regardless; nothing switches Renovate off on one."
  type        = bool
  default     = false
  nullable    = false
}

variable "actions_push_bypass" {
  description = "Whether the repository's own workflows may push to the default branch past the baseline. A deploy key with write access bypasses the ruleset, and the workflows push with it from the DEFAULT_BRANCH_PUSH_KEY Actions secret; OpenTofu creates both. A push with it bypasses every rule, signed commits included, and, unlike a GITHUB_TOKEN push, starts workflow runs. Every workflow there reaches the branch through a reviewed pull request first, so this trusts them with what they do after a merge."
  type        = bool
  default     = false
}

variable "owner_push_bypass" {
  description = "Whether the admin role may push to the default branch directly, past every rule, signed commits included, rather than only merge a pull request past them. For a repository a tool on the owner's machine commits to unattended, such as a scheduled backup: its commits reach the branch without a pull request or CI."
  type        = bool
  default     = false
}

variable "tag_rulesets" {
  description = "Tag rulesets beyond the baseline, by ruleset name. include lists the tag patterns each covers, as refs/tags/<pattern>; update forbids moving a matching tag and deletion forbids deleting one. Nobody bypasses them, the admin role included, and creating a matching tag stays allowed."
  type = map(object({
    include  = list(string)
    update   = optional(bool, false)
    deletion = optional(bool, false)
  }))
  default  = {}
  nullable = false

  validation {
    condition     = !contains(keys(var.tag_rulesets), "baseline")
    error_message = "A tag ruleset cannot be named baseline: that is the name of the default branch's ruleset."
  }

  validation {
    condition     = alltrue([for ruleset in values(var.tag_rulesets) : length(ruleset.include) > 0 && alltrue([for pattern in ruleset.include : startswith(pattern, "refs/tags/")])])
    error_message = "Every tag ruleset must include at least one pattern, and each must start with refs/tags/."
  }
}

variable "environments" {
  description = "Deployment environments, by name, each with the branch patterns whose workflow runs may deploy to it; a run from any other branch, or from a tag, never reaches the environment or the secrets it holds. Secret values stay with GitHub, set with gh secret set --env."
  type = map(object({
    branches = list(string)
  }))
  default  = {}
  nullable = false

  validation {
    condition     = alltrue([for environment in values(var.environments) : length(environment.branches) > 0])
    error_message = "Every environment must allow at least one branch: an environment without one is open to every branch."
  }
}

variable "sha_pinning_required" {
  description = "Whether to require every action, including those from the owner and from GitHub, to be pinned to a full commit SHA. Reusable workflows can still be referenced by tag. A workflow that uses an action by tag stops starting once this is on. False leaves the repository's current setting untouched rather than turning it off."
  type        = bool
  default     = true
}

variable "required_checks" {
  description = "Check names, reported by GitHub Actions, that must pass on the default branch of every repository. The single gate job required is always among them, defined in the repository's own CI workflow, never in a called (reusable) workflow, because a job of a called workflow is not guaranteed to report its check under its own job name. The gate runs with if: always(), because a skipped required check does not block a merge; where jobs are selected from the change, it accepts a skipped job only when the job was not selected to run. Other names are for checks a repository reports from a workflow of their own."
  type        = list(string)
  default     = ["required"]

  validation {
    condition     = contains(var.required_checks, "required")
    error_message = "required_checks must include required: it is the one gate every repository's CI reports."
  }
}

variable "ci_stage" {
  description = "How far the fleet CI policy reaches into the repository. off: nothing. synced: workflow-sync keeps .github/workflows/baseline.yml equal to the rendering of fleet/baseline.yml.tmpl, and repo-conformance reports the workflow rules without failing. gated: the check baseline, which that workflow reports, is required too, and the toolchain-independent workflow rules fail the conformance check. strict: the toolchain rules of the repository's CI profile fail it as well. A repository moves to gated only after the pull request adding baseline.yml has merged: an open pull request without the file never reports the check."
  type        = string
  default     = "off"
  nullable    = false

  validation {
    condition     = contains(["off", "synced", "gated", "strict"], var.ci_stage)
    error_message = "ci_stage must be off, synced, gated or strict."
  }
}
