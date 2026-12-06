# GitLab

Saddle runs on GitLab, on gitlab.com or a host of your own, through the
[GitLab CLI](https://gitlab.com/gitlab-org/cli), `glab`. It opens a merge
request for each task, reads its pipeline, sends a red one back to the
task's agent, and asks GitLab to merge it. How GitLab maps onto saddle's
forge interface is in [ADR 0001](adr/0001-forge-layer.md).

## Setup

1. Install `glab` and sign in for the host your remote is on:

   ```sh
   glab auth login --hostname gitlab.com      # or your own host
   ```

2. Run `saddle init`. When origin's host has "gitlab" in its name it writes
   `[forge] cli = "glab"` and origin's default branch as `[repo] base`. For
   a GitLab under another name, or a repo you set up before this, set it in
   `.saddle/config.toml`:

   ```toml
   [forge]
   cli = "glab"
   ```

3. Run `saddle doctor`. Its forge row reads "glab is signed in".

## What to know

- **Pipelines.** A merge request's checks are the jobs of its head
  pipeline. Saddle waits for all of them, or for the ones `[ci] required`
  names, and then asks for the merge. A job with `allow_failure` and a
  manual job never hold a merge request. A pipeline that failed without
  a failed job (its YAML is wrong, or GitLab would not run it for your
  account) counts as one failed check, `pipeline`.
- **No pipeline at all.** Saddle waits for checks before it merges, so in
  a project without CI set `[ci] required = "forge"`: GitLab requires
  none, and the merge request merges as soon as it is open and clean.
- **Merge method.** The project's setting applies. With "Fast-forward
  merge" or "Merge commit with semi-linear history", saddle has GitLab
  rebase a merge request that is behind before it merges, one at a time.
  Saddle squashes when the project allows it and `[merge] method` does not
  say otherwise.
- **Approvals.** Saddle cannot give them. A merge request that waits for
  one shows as waiting on review.
- **Tickets.** An issue with the `[tickets] label` is a ticket once someone
  with Developer access or more added the label. Issues and merge requests
  are numbered apart: `#7` is the issue, `!7` the merge request, though
  saddle's own messages still write `#` for both (#1044).
- **Not read on GitLab:** code-owner approval, signed-commit rules and the
  API's rate limit. Merge trains are detected, but saddle does not know
  when a merge request is in one.
