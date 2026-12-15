# Backports

Open a pull request from your fork to the maintained release branch. Link the
original pull request and describe any changes required to resolve conflicts.

For example, to backport a squash-merged change to `release/v1_10_x`, start
with a clean checkout. In this example `upstream` is the SAP repository,
`origin` is your fork, and `COMMIT_SHA` is the merged commit.

```bash
git fetch upstream
git switch --no-track -c backport/my-change upstream/release/v1_10_x
git cherry-pick -x COMMIT_SHA
git push --set-upstream origin backport/my-change
gh pr create --repo SAP/crossplane-provider-btp --base release/v1_10_x --head YOUR_LOGIN:backport/my-change
```
