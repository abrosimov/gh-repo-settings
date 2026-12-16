variable "name" {
  description = "Repository name, without the owner. The owner comes from the provider configuration."
  type        = string
}

variable "visibility" {
  description = "Repository visibility as GitHub reports it. Read, never written: the baseline does not change who can see a repository."
  type        = string

  validation {
    condition     = contains(["public", "private", "internal"], var.visibility)
    error_message = "The visibility must be public, private or internal."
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
  description = "Repository topics as GitHub reports them, or as declared for a repository OpenTofu is about to create, which gets them at creation. Presentation, except managed-by-renovate, which renovate_enabled alone decides."
  type        = list(string)
  default     = []
  nullable    = false
}

variable "renovate_enabled" {
  description = "Whether the self-hosted Renovate runner covers the repository: it discovers only repositories carrying the topic managed-by-renovate, which this adds when true and removes when false."
  type        = bool
  default     = false
}

variable "ci_gated" {
  description = "Whether required_checks must pass on the default branch. The stacks default it to false: a repository declares true only once its CI on pull requests reports the checks after jobs that do real work, otherwise every merge blocks or passes on an empty gate. The checks come from jobs of the repository's own CI workflow, not of a called (reusable) workflow: see required_checks."
  type        = bool
  default     = false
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

variable "actions_enabled" {
  description = "Whether GitHub Actions is on: the repository's own declaration, or the stack-wide switch when it declares none."
  type        = bool
  default     = true
}

variable "actions_required" {
  description = "Keeps GitHub Actions on whatever actions_enabled says. For a repository whose own CI applies this configuration: with Actions off there, only a local apply could turn them back on."
  type        = bool
  default     = false
}

variable "sha_pinning_required" {
  description = "Whether to require every action, including those from the owner and from GitHub, to be pinned to a full commit SHA. Reusable workflows can still be referenced by tag. A workflow that uses an action by tag stops starting once this is on. False leaves the repository's current setting untouched rather than turning it off."
  type        = bool
  default     = true
}

variable "required_checks" {
  description = "Check names, reported by GitHub Actions, that must pass on a gated repository. The convention is the single gate job required, defined in the repository's own CI workflow, never in a called (reusable) workflow, because a job of a called workflow is not guaranteed to report its check under its own job name. The gate runs with if: always(), because a skipped required check does not block a merge; where jobs are selected from the change, it accepts a skipped job only when the job was not selected to run. Another list is for a repository whose CI does not expose required yet."
  type        = list(string)
  default     = ["required"]

  validation {
    condition     = length(var.required_checks) > 0
    error_message = "required_checks must name at least one job: an empty list would gate on nothing."
  }
}
