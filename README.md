# gh-repo-settings

One set of repository settings for every non-fork repository of `abrosimov` and of the
`abrosimov-tech` organisation, plus the organisation's own settings, managed with OpenTofu.

## What the baseline enforces

Every repository gets the same policy from [`modules/repo-baseline`](modules/repo-baseline):

| Area | Setting |
|---|---|
| Merging | merge commit only, squash and rebase off; auto-merge on; head branch deleted after merge |
| Ruleset `baseline` on the default branch | no deletion, no force-push, signed commits required, pull request required with zero approvals, merge commit only; the admin role bypasses it only when merging a pull request, never by pushing, except in a repository declaring `owner_push_bypass`, where it may push past every rule; in a repository declaring `actions_push_bypass` a deploy key with write access bypasses it, and the repository's workflows push with the one OpenTofu creates and stores in the Actions secret `DEFAULT_BRANCH_PUSH_KEY` — a push with it bypasses every rule, signed commits included, and, unlike a `GITHUB_TOKEN` push, starts workflow runs. It is the only ruleset on a default branch |
| Tag rulesets | none, unless an entry in `abrosimov` declares `tag_rulesets` (see [Creating a repository](#creating-a-repository)): each, by its name, covers the tag patterns it includes and forbids moving (`update`) or deleting (`deletion`) a matching tag, or both; nobody bypasses it, the admin role included, and creating a matching tag stays allowed |
| Environments | none, unless an entry in `abrosimov` declares `environments` (see [Creating a repository](#creating-a-repository)): each, by its name, is reached only by workflow runs from the branches it lists; an environment GitHub already has is adopted. Secret values stay with GitHub |
| CI gate | on every repository, without exception: the check `required` from GitHub Actions must pass (`required_checks` adds others a repository reports from a workflow of their own); not required to be up to date with the base. The plan stops while a repository's default branch carries no run of these checks (see [Gating every repository on CI](#gating-every-repository-on-ci)) |
| Actions | on everywhere, with no switch, since every repository is gated on its CI; all actions allowed; pinning to a full commit SHA enforced (`enforce_sha_pinning` in the stack); `GITHUB_TOKEN` read-only by default and unable to approve pull requests |
| Fleet CI policy | per repository, by stage: the managed workflow `baseline.yml` (gitleaks, actionlint, zizmor, the workflow rules), its check `baseline` from the gated stage on, and the workflow rules checked on every plan (see [Fleet CI policy](#fleet-ci-policy)) |
| Security | Dependabot alerts on (Renovate reads them), Dependabot security pull requests off (Renovate raises them); secret scanning and push protection on public repositories |
| Renovate | on for every public repository, and on a private one only when its entry in `abrosimov` declares `renovate_private = true`: the self-hosted Renovate runner covers a repository only when it carries the topic `managed-by-renovate`, which the baseline adds to those repositories and removes from any other. An entry declaring `renovate_enabled` stops the plan |

The default branch is always `master`. Identity and presentation — name, description, topics,
visibility — are set only when OpenTofu creates a repository and never touched afterwards, except
the visibility of an entry in `abrosimov` declaring `visibility_managed` (see
[Changing the visibility](#changing-the-visibility)). The other exception is the topic
`managed-by-renovate`: it is policy, follows the visibility GitHub reports
(the declared one for a repository about to be created) and `renovate_private` on every plan, and
is added or removed on
GitHub by the next apply whatever was set there by hand. A repository made public or private on
GitHub gains or loses Renovate on the next apply. Every other topic stays with GitHub.

## Layout

- `modules/repo-baseline` — the per-repository policy.
- `stacks/abrosimov`, `stacks/abrosimov-tech` — one root per owner. Each lists every repository the
  owner has in `declared_repositories`, checks the list against GitHub on every plan, and adopts
  existing ones through `import` blocks; the organisation stack also manages organisation settings
  and its Actions policy.
- `repo-template` (a repository of `abrosimov`) — the template new repositories are generated from.
- `cmd/tofu-sshagent-key` — the key provider OpenTofu runs to encrypt and decrypt state.
- `cmd/repo-conformance` — the check of each repository's licence, community health files and gate.
- `cmd/blocked-pipelines` — the report of pipelines that are blocked rather than red.
- `fleet/` — the template of the managed `baseline.yml`, the image it runs and that image's
  Dockerfile; `cmd/fleet-baseline` is the command inside the image, `cmd/workflow-sync` keeps every
  repository's copy of the workflow up to date.
- `internal/workflowfacts`, `internal/fleetpolicy` — workflows read into facts, and the workflow
  rules in Rego that judge them.
- `encryption/recipients.json` — the state key wrapped once per enrolled SSH key. Public by design.
- `stacks/abrosimov/delivery.tf` — this repository's CI/CD environments and the state branch rule.
- branch `tofu-state` — the encrypted state files.

## Creating a repository

`declared_repositories` in the owner's stack is the list of every repository the owner has, forks
aside. Add an entry with a visibility and merge:

```hcl
"new-service" = {
  visibility  = "private"
  description = "What it is for"
}
```

In `abrosimov` it is generated from `repo-template`: a pinned Renovate preset, CI with the
`required` check, `.gitignore` and the Apache-2.0 licence, in one commit GitHub signs. Set
`template = null` for an empty repository with an initial commit instead; `abrosimov-tech` has no
template yet. Later changes to the template never reach repositories already generated from it.

Visibility, description, topics and `is_template` are presentation, set at creation only, unless
the entry declares `visibility_managed` (see
[Changing the visibility](#changing-the-visibility)); later edits happen on GitHub, which is why most existing entries are empty (`"cv" = {}`). GitHub Actions
and the CI gate have no switch: every repository has both. Renovate follows the visibility, and a
private repository is added with `renovate_private = true` in its entry, so `managed-by-renovate`
is the one topic not to edit on GitHub, and declaring it in `topics` has no effect.

A repository in `abrosimov` whose published tags must never change once pushed, such as Go module
versions, which the Go checksum database fixes on first fetch, declares a tag ruleset in its entry,
by name:

```hcl
"ergaleia-proto" = {
  tag_rulesets = {
    "release-tags" = {
      include  = ["refs/tags/v*"] # tag patterns, each starting with refs/tags/
      update   = true             # a matching tag cannot be moved
      deletion = true             # a matching tag cannot be deleted
    }
  }
}
```

Nobody bypasses a tag ruleset, the admin role included, so a tag it covers is fixed for good once
pushed. Creating a matching tag stays allowed, to a release workflow's `GITHUB_TOKEN` too. Unlike
presentation, `tag_rulesets` is policy: it applies on every plan, and a ruleset edited or deleted
on GitHub is restored by the next apply.

A repository whose workflows publish or deploy from an environment, such as a package released to
PyPI through trusted publishing, declares that environment and the branches that may reach it:

```hcl
"ergaleia-proto" = {
  environments = {
    "pypi" = { branches = ["master"] } # branch patterns; at least one
  }
}
```

A run from any other branch, or from a tag, waits for the environment and never gets it, so neither
its secrets nor a registry's trusted publisher, which names the environment, trust it. GitHub
creates an environment the first time a job names it, open to every branch; the next apply adopts
it and restricts it. Like `tag_rulesets`, `environments` is policy and is restored on every apply.
Secret values are set with `gh secret set --env`, never through OpenTofu.

The list and GitHub must agree. A repository created by hand on GitHub stops every plan until it has
an entry — the plan names it — and the daily scheduled plan on `master` fails until then, which
GitHub reports by mail. Adding the entry adopts the repository on the next apply.

## Changing the visibility

A repository in `abrosimov` that must change its visibility after creation, or keep the one it
has, declares it with `visibility_managed`:

```hcl
"daidalos" = {
  visibility         = "public"
  visibility_managed = true
}
```

The declared visibility then applies on every plan, and one changed on GitHub is restored by the
next apply. An entry declaring `visibility_managed` without a visibility stops the plan. Every other
entry keeps the visibility GitHub reports, so its plan never changes it.

Secret scanning, push protection and Renovate follow the visibility GitHub reports, not the
declared one: GitHub refuses secret scanning on a repository that is still private, and the
provider sends it before it changes the visibility. So a repository made public this way gains
them on the apply after the one that made it public: re-run the `apply` job of that run on
`master`, or let the next merge do it.

## Default branch

Every repository's default branch is `master`. A repository whose default branch has another name
gets it renamed on the next apply. An empty repository has no branch yet, so its first push decides:
push `master` first.

## Licence and community health files

OpenTofu manages settings, not the files in a repository, so `cmd/repo-conformance` checks two
rules for every repository of `abrosimov` that is neither a fork, archived nor empty:

- **Licence.** The licence GitHub detects on the repository is `Apache-2.0`.
- **No community health overrides.** The default branch has none of `CODE_OF_CONDUCT`,
  `CONTRIBUTING`, `SECURITY`, `SUPPORT`, `ACCESSIBILITY`, `FUNDING`, `VULNERABILITY_REPORT` or
  `pull_request_template` (any case, any extension) and no `ISSUE_TEMPLATE`, `DISCUSSION_TEMPLATE`
  or `PULL_REQUEST_TEMPLATE` directory in its root, `.github/` or `docs/`, so the defaults from the
  public `abrosimov/.github` repository apply everywhere. `.github` itself is exempt from this rule,
  not from the licence one.

There are no exceptions per repository. The check prints one line per repository and broken rule
and exits 1 when any exists, or 2 when it cannot read GitHub. The `plan` job runs it for
`abrosimov`, and for `abrosimov-tech` with `--only-gate`, which checks the gate rule below alone,
so pull requests and the daily run fail on drift; locally, run `task conformance`.

The same run checks the gate: every check the default branch requires — `required` and any other
context of its ruleset — must have a GitHub Actions job on the head of the default branch, or
failing that on the head of its last merged pull request, whatever that job's result. The check
reads workflow jobs rather than check runs, because a fine-grained token cannot read the check runs
of a private repository; a job reports a check run of its own name.

The check reads the REST API with the token in `GITHUB_TOKEN`, retrying a request that fails with
502, 503, 504 or a network error. For a user the token must be that user's own, since GitHub lists
a user's private repositories only to the user; a fine-grained token needs read access to
Metadata, Contents, Actions and Pull requests. A request refused for a missing permission exits 2
and names the permission.

## Blocked pipelines

The `blocked-pipelines` workflow runs every three hours, and on demand, for both owners. It lists
pipelines that are blocked rather than red, each with the repository, the place (pull request or
branch, check or workflow, link), who (the pull request's author or the run's triggering actor)
and since when:

| Kind | Means |
|---|---|
| missing required check | an open pull request whose head has no job for a check its base branch requires |
| stuck check | a required job of an open pull request queued or in progress for longer than the grace period |
| stuck run | a workflow run queued, waiting, pending, requested or awaiting approval for longer than the grace period |
| workflow never started | a run that ended in `startup_failure` within the last day, such as one using an action by tag |
| blocked by a rule | an open pull request with every required check passing that GitHub still reports as blocked, such as one with unsigned commits |

Drafts and red checks are left out: a failing check is its pull request's own business. The grace
period is one hour. The table lands in the run's summary; a run that finds anything fails, which
GitHub reports by mail. Locally, run `task blocked [OWNER=abrosimov-tech]`.

## How changes ship

CI does the work; a laptop plans freely and applies only in an emergency (see
[Running it locally](#running-it-locally)).

1. Open a pull request. The `plan` job plans both stacks with read-only tokens and puts each plan
   in the run's summary; a failed plan fails `required`.
2. Merge it. The `apply` job applies both stacks with write tokens and commits the state to the
   `tofu-state` branch. The `sync` job then brings the managed workflow of every repository the
   [fleet CI policy](#fleet-ci-policy) reaches up to date, and `publish` pushes the image that
   workflow runs.

Secrets live in two environments of this repository and are set with `gh secret set --env`:

| Secret | `plan` | `apply` |
|---|---|---|
| `CI_SSH_KEY` | the CI ed25519 private key, enrolled as a state-key recipient | same |
| `GH_TOKEN_ABROSIMOV` | fine-grained token for `abrosimov`, read-only, including Actions and Pull requests | same owner, read and write |
| `GH_TOKEN_ABROSIMOV_TECH` | fine-grained token for `abrosimov-tech`, read-only, including Actions and Pull requests | same owner, read and write |
| `FLEET_SYNC_CLIENT_ID`, `FLEET_SYNC_PRIVATE_KEY` | — | the client id and a private key of the `fleet-sync` GitHub App, installed on both owners with Contents, Pull requests and Workflows read and write; needed once any repository is past the off stage |

`apply` is reachable from `master` only; `plan` runs for pull requests from this repository, never
from forks. The environments themselves are managed in `stacks/abrosimov/delivery.tf`; their secret
values never pass through OpenTofu.

## State

The state of each stack is a file on the `tofu-state` branch: `abrosimov.tfstate`,
`abrosimov-tech.tfstate`. The baseline ruleset protects only the default branch, so CI pushes the
branch with the workflow token; a separate ruleset forbids deleting or force-pushing it.

## Running it locally

Plan from a laptop freely: it only reads, and it sees what a read-only CI token cannot, such as the
merge settings. Apply through a pull request; a local apply is the emergency path, for when CI
cannot apply.

Requirements: [Task](https://taskfile.dev), OpenTofu 1.13 or newer, Go as pinned in `go.mod`, the
`gh` CLI logged in (the provider uses `gh auth token` when `GITHUB_TOKEN` is unset), and an enrolled
ed25519 key in `ssh-agent`. The organisation stack also reads the billing email and the Actions
policy, which need the `admin:org` scope: `gh auth refresh -h github.com -s admin:org`.

| Task | What it does |
|---|---|
| `task state:setup` | once: checks out the state branch as a worktree in `.tofu-state` |
| `task plan [OWNER=abrosimov-tech]` | pulls the state, then plans one stack (`abrosimov` by default) |
| `task apply [OWNER=abrosimov-tech]` | pulls the state, applies one stack after confirmation, pushes the state |
| `task state:pull`, `task state:push` | brings the state up to date; commits and pushes it after a state edit |
| `task check` | the checks CI runs: `tofu fmt -check`, `go vet`, `go test`, golangci-lint, `tofu validate` |
| `task fmt` | formats OpenTofu and Go sources |
| `task conformance` | checks every repository of `abrosimov` against the [licence and community health rules](#licence-and-community-health-files) and the gate |
| `task blocked [OWNER=abrosimov-tech]` | lists the [blocked pipelines](#blocked-pipelines) of one owner |
| `task key:list`, `key:enroll`, `key:revoke FINGERPRINT=…`, `key:init` | state-key recipients, see [State encryption](#state-encryption) |

The state has no lock shared with CI, so `task apply` refuses to start unless:

- `HEAD` is `origin/master` and nothing under `stacks` or `modules` is uncommitted: the next CI
  apply would revert anything master does not have;
- no CI run on `master` is still going: two applies at once leave one state unpushed;
- `.tofu-state` has no uncommitted changes.

It pushes the state even when the apply fails part-way, because whatever it changed is recorded
there.

## Gating every repository on CI

Every repository is gated, so every repository's CI must report the gate.

1. Add a gate job to the repository's own CI workflow, named exactly `required`:

   ```yaml
   required:
     name: required
     if: always()
     needs: [lint, test] # every other job
     runs-on: ubuntu-26.04
     steps:
       - run: test "${{ contains(needs.*.result, 'failure') || contains(needs.*.result, 'cancelled') }}" = false
   ```

   Keep the gate in the calling workflow, never in a called (reusable) workflow. The ruleset
   matches the check name exactly: a job of the calling workflow reports under its own `name`,
   while a job of a called workflow is not guaranteed to report its check under its own job
   name.

   The gate must never be skipped, hence `if: always()`: GitHub reports a skipped job as a
   success, and a skipped required check does not block a merge.

   This expression fails on a failed or cancelled job and lets every skipped job through,
   including one skipped by mistake; a job skipped because one it needs failed still fails the
   gate through that failure. A repository that skips jobs by selecting them from the change
   uses the gate of the [Go CI standard](https://github.com/abrosimov/.github#go-ci-standard)
   instead: it accepts a skipped job only when the plan did not select it, and fails on a
   selected job that did not succeed.

   The workflow must run on every pull request: a `paths:` filter leaves pull requests outside
   those paths without the check, and they never merge.

   The workflow must also run on push to the default branch: that run is what the plan checks for.
   Every action it uses must be pinned to a full commit SHA: with pinning enforced, a workflow that
   references an action by tag never starts.

2. Declare `required_checks` in the repository's entry only when its CI reports other checks too;
   `required` is always one of them.

A check no workflow reports would block every merge. So `cmd/repo-conformance` stops the plan while
the head of a repository's default branch, or failing that the head of its last merged pull
request, carries no run of every check the repository requires, and names the repository and the
missing check. A new repository from `repo-template` reports `required` from its first commit, and
its CI can be started by hand on `master` to give the head a run again.

## Fleet CI policy

Every repository owns its own CI workflow and job graph. What every repository's CI must share is
owned here instead: a managed workflow, `.github/workflows/baseline.yml`, rendered for each
repository from `fleet/baseline.yml.tmpl`, and a set of workflow rules checked against all of the
repository's workflows.

### The baseline workflow

It runs on every pull request and on every push to `master`, in jobs that each run one subcommand
of `fleet-baseline` from the image `fleet/baseline-image` names by digest:

| Job | Does |
|---|---|
| `gitleaks` | scans the commits the change adds for secrets |
| `actionlint` | lints every workflow, with the repository's runner label known |
| `zizmor` | audits every workflow with the auditor persona, no severity or confidence threshold, and the online audits on |
| `policy` | checks the workflow rules below at the repository's stage |
| `baseline` | the check the ruleset requires from the gated stage on; fails unless every job above succeeded |

The workflow has no `run:` step and no repository-specific line other than the runner label, the
stage and the profile. Its copy in a repository is not edited there: `workflow-sync` replaces it,
and the plan reports it as drift until then.

A new image is published from `master` with the tag `master`; Renovate moves `fleet/baseline-image`
to its digest, and the next sync carries it to every repository. The package
`ghcr.io/abrosimov/fleet-baseline` must be public, so that private repositories pull it without a
token.

### Stages

Each entry of `declared_repositories` may set `ci_stage`, `ci_profile` and `ci_runner`; the
defaults are in `ci_policy.tf` of the stack.

| Stage | Managed workflow synced | `baseline` required | Rules for every toolchain | Rules of the profile |
|---|---|---|---|---|
| `off` | no | no | no | no |
| `synced` | yes | no | reported | no |
| `gated` | yes | yes | fail the plan | reported |
| `strict` | yes | yes | fail the plan | fail the plan |

A repository moves from `synced` to `gated` only after the pull request adding `baseline.yml` has
merged: an open pull request without the file never reports the check. Every plan lists the
repositories below `strict`, so a partial rollout stays in view.

### Workflow rules

For every toolchain:

| Rule | Holds when |
|---|---|
| `shell` | no `shell` in any `defaults.run` or step |
| `continue-on-error` | no `continue-on-error` on any job or step, composite action steps under `.github` included |
| `write-permissions` | no `write-all`, no write scope at workflow level, and a job-level write scope only where `internal/fleetpolicy/policies/allowlist.json` names the repository, workflow, job and scope |
| `forbidden-trigger` | no `pull_request_target` and no `workflow_run` |
| `required-triggers` | the workflow with the job `required` runs on push to the default branch and on pull requests into it when they are opened, synchronised and reopened, with no `paths` or `paths-ignore` filter and no branch filter that leaves the default branch out |
| `required-gate` | the job `required` cannot be skipped: an `if:` it has is `always()`, and with `needs:` it has one |
| `yaml-anchors` | no YAML anchor or alias in any workflow |
| `zizmor-suppression` | no zizmor configuration, and no `zizmor: ignore` comment in any YAML file under `.github`, composite actions included: findings are fixed, not silenced |
| `actionlint` | actionlint finds nothing |
| `baseline` | `baseline.yml` equals its rendering; checked by the plan only |
| `workflow-syntax` | every workflow and composite action under `.github` parses |

Profile `taskfile`, the only one so far:

| Rule | Holds when |
|---|---|
| `task-run` | every `run:`, in workflows and in composite actions under `.github`, is one line, `task [--dir <dir>] <target> [NAME=value …]`, with no `${{ }}`: values reach the task through `env:`. A composite step's `shell` is a plain one (bash, sh, pwsh, powershell, cmd), and no step uses a local action outside `.github`, whose steps the rules do not read |
| `shell-env` | no `env:` block sets `BASH_ENV` or `ENV`, which the shell would source before the task, and none is a single `${{ }}` expression |
| `taskfile` | a Taskfile is at the repository root |
| `setup-task` | every job with a `run:` step installs Task with `abrosimov/.github/.github/actions/setup-task` pinned to a commit before its first one |

The plan checks the rules on the head of each repository's default branch, with the stages this
change declares; the baseline workflow checks them on every pull request. The plan reads each
repository's workflows with the token it already has (Contents read).

A pull request here may change a repository's rendering of `baseline.yml` (its stage or runner, the
template, the image digest), which reaches the repository only through the sync after the apply. So
the plan of a pull request reports `baseline` drift and does not fail on it
(`repo-conformance --report-baseline-drift`); the daily plan fails on drift the sync did not
remove. When a repository's copy already equals its rendering, or the repository has moved to `off`,
`workflow-sync` closes any sync pull request still open for it and deletes its branch.

## State encryption

The state and plan files sit on a branch of a public repository, and they hold everything OpenTofu
knows about the repositories. So they are never written in the clear: OpenTofu encrypts them with
AES-GCM, and the key comes from `cmd/tofu-sshagent-key`, which OpenTofu runs as an external key
provider. The goal is that whoever has an enrolled SSH key in `ssh-agent` (a laptop, CI) can read
and write the state, nobody else can, and no symmetric secret has to be stored or passed around.

### Two keys

- **DEK, the data key** — a random 32-byte AES key that encrypts the state and plan files. There is
  one for the whole repository, and it is never stored in the clear anywhere.
- **KEK, a key-encryption key** — one per enrolled SSH key. It encrypts ("wraps") a copy of the DEK.
  It is not stored either: it is derived anew on every run from a signature that `ssh-agent` makes.

The DEK is wrapped once per enrolled key, and the wrapped copies are kept in
`encryption/recipients.json`. Any one enrolled key unwraps its copy and gets the same DEK.
Two levels keep the keys independent: adding or removing a laptop rewraps one copy of the DEK and
leaves the state as it is, and every key sees the same state.

### Deriving the KEK

1. The agent signs a fixed challenge in the SSHSIG format, under the namespace
   `tofu-state@gh-repo-settings`; that is what `ssh-keygen -Y sign -n tofu-state@gh-repo-settings`
   would sign. The namespace keeps this signature apart from SSH logins and git commit signatures,
   and the reverse: no signature made for another purpose yields the KEK.
2. The signature is checked against the key, then fed to HKDF-SHA256 with the key's fingerprint as
   the salt, which gives a 32-byte KEK.

An ed25519 signature is deterministic, so the same key and the same challenge give the same KEK every
time. That is why only ed25519 keys are accepted: ECDSA signatures are randomised, so their KEK
would change from run to run.

The signature only has to stay secret as long as the state does. Whoever can make your agent sign
this challenge — through agent forwarding to a host you do not trust, say — can derive your KEK.

### What a run does

```mermaid
flowchart TD
    tofu["tofu plan / apply"] -- "external key provider" --> cmd["tofu-sshagent-key key"]
    cmd -- "list keys" --> agent[("ssh-agent")]
    cmd -- "read" --> file["encryption/recipients.json"]
    agent -- "ed25519 key whose fingerprint<br/>is in recipients.json" --> sign
    sign["agent signs the challenge<br/>(SSHSIG, namespace tofu-state@gh-repo-settings)"]
    sign -- "signature" --> hkdf["HKDF-SHA256<br/>salt = fingerprint"]
    hkdf -- "KEK" --> unwrap["AES-GCM open<br/>nonce + wrapped_key from the key's entry<br/>AAD = namespace + fingerprint"]
    file -- "nonce, wrapped_key" --> unwrap
    unwrap -- "DEK" --> tofu
    tofu -- "AES-GCM with the DEK" --> state[(".tofu-state/*.tfstate<br/>branch tofu-state")]
```

The key provider tries the enrolled keys in the agent's order and stops at the first that unwraps
its copy. The DEK goes to OpenTofu on stdout and is never written to disk.

### `encryption/recipients.json`

```json
{
  "recipients": [
    {
      "fingerprint": "SHA256:AnxjIWWcb2OQreVuBksQcA2AxImy6VXXia6CvnzfgOE",
      "comment": "gh-repo-settings-ci",
      "nonce": "M+MbwONYRkU1Bd2o",
      "wrapped_key": "pbWh86E4d02mCdHWKn11LIJK2FFv3WFuP7VAh3XL10H6DNea01Gt+SM1UQgTkier"
    }
  ],
  "version": 1
}
```

| Field | Meaning |
|---|---|
| `version` | Format version. A file with any other version is refused. |
| `fingerprint` | SHA-256 fingerprint of the enrolled key, as `ssh-add -l -E sha256` prints it. It is how a key in the agent finds its entry, the HKDF salt, and part of the AAD, so a `wrapped_key` moved to another entry fails to open. |
| `comment` | The key's comment in the agent when it was enrolled. For people only: `list` and `revoke` show it; it plays no part in the cryptography and can be edited by hand. |
| `nonce` | The 12-byte AES-GCM nonce used to wrap this copy, base64. |
| `wrapped_key` | The DEK encrypted under this key's KEK: 32 bytes of ciphertext and a 16-byte GCM tag, base64. |

Entries are sorted by fingerprint. The public keys themselves are not stored: the agent supplies the
key, and the fingerprint is enough to find its entry.

The file is public by design. A `wrapped_key` opens only with a signature from its private key, and
enrolling a new key needs the DEK, so it needs a key that is enrolled already. CI and every laptop
read the file from the checkout, so it lives in the repository rather than on one machine; without it
the DEK is gone.

### Managing keys

```sh
task key:list
task key:enroll
task key:revoke FINGERPRINT=SHA256:…
```

`list` shows the enrolled keys and which are in the agent now; `enroll` wraps the key for every new
ed25519 key in the agent. To enrol a new laptop, have an already enrolled key and the new key in the
agent at the same time, run `task key:enroll` and commit `encryption/recipients.json`.

`enroll` records the comment the agent reports, usually `user@hostname`, in a public file. Give the
key a neutral comment first (`ssh-keygen -c -C mac-m1-pro-max-home -f ~/.ssh/id_ed25519`, then add it
to the agent again), or edit `comment` in the file before committing.

The CI key (`gh-repo-settings-ci`) was enrolled the same way: added to the agent for one `enroll`,
then removed. To replace it, generate a new key, enrol it, store it in `CI_SSH_KEY` in both
environments, and revoke the old fingerprint.

Revoking a key removes its wrapping but not its knowledge of the data key, and the git history
keeps every earlier state. If a key is compromised, rotate the data key: move the current
configuration into a `fallback` block, initialise a new recipients file, apply, and commit.

If every key is lost, delete the state files and apply: the `import` blocks adopt every repository
again, so nothing is lost but the history.

## Archiving a repository

In `abrosimov`, OpenTofu archives a repository, and renames it on the way if its name is to be
reused. In one pull request, drop its entry from `declared_repositories`, and in
`stacks/abrosimov/archived.tf` add it to `archived_repositories` and carry its state over:

```hcl
"<name>-legacy" = { renamed_from = "<name>" }

moved {
  from = module.repo["<name>"].github_repository.this
  to   = github_repository.archived["<name>-legacy"]
}
```

The apply removes the baseline's rules from the repository, then renames and archives it. Once it
has run, a second pull request drops `renamed_from` and the `moved` block; only then can
`declared_repositories` declare a new repository under the old name. The entry in
`archived_repositories` stays.

## When a repository leaves the set

Archiving by hand, transferring or deleting a repository removes it from discovery while its entry is still
in `declared_repositories`, and the plan stops: an entry with no visibility cannot be created, and
one with a visibility would be created again. Open a pull request that drops the entry; dropping it
alone stops the plan at `prevent_destroy`, so before merging, forget the repository from the state
(a `removed` block cannot name a single `for_each` instance):

```sh
tofu -chdir=stacks/abrosimov state rm 'module.repo["<name>"]'
```

Then push the updated state with `task state:push` and merge.
