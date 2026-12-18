# Contributing to an SAP Open Source Project

> [!TIP]
> New here? Read the [Contribution Guidelines](https://sap.github.io/crossplane-provider-docs/docs/contribution/contribution-guidelines) first. This file adds only what is specific to this repository.

## General Remarks

You are welcome to contribute content (code, documentation etc.) to this open source project.

There are some important things to know:

1. You must **comply to the license of this project**, **accept the Developer Certificate of Origin** (see below) before being able to contribute. The acknowledgement to the DCO will usually be requested from you as part of your first pull request to this project.
2. Please **adhere to our [Code of Conduct](https://github.com/SAP/.github/blob/main/CODE_OF_CONDUCT.md)**.
3. If you plan to use **generative AI for your contribution**, please see our guideline below.
4. **Not all proposed contributions can be accepted**. Some features may fit another project better or doesn't fit the general direction of this project. Of course, this doesn't apply to most bug fixes, but a major feature implementation for instance needs to be discussed with one of the maintainers first. Possibly, one who touched the related code or module recently. The more effort you invest, the better you should clarify in advance whether the contribution will match the project's direction. The best way would be to just open an issue to discuss the feature you plan to implement (make it clear that you intend to contribute). We will then forward the proposal to the respective code owner. This avoids disappointment.

## Developer Certificate of Origin (DCO)

Contributors will be asked to accept a DCO before they submit the first pull request to this projects, this happens in an automated fashion during the submission process. SAP uses [the standard DCO text of the Linux Foundation](https://developercertificate.org/).

## Contributing with AI-generated code

As artificial intelligence evolves, AI-generated code is becoming valuable for many software projects, including open-source initiatives. While we recognize the potential benefits of incorporating AI-generated content into our open-source projects there a certain requirements that need to be reflected and adhered to when making contributions.

Please see our [guideline for AI-generated code contributions to SAP Open Source Software Projects](https://github.com/SAP/.github/blob/main/CONTRIBUTING_USING_GENAI.md) for these requirements.

## How to Contribute

Follow the [Contribution Guidelines](https://sap.github.io/crossplane-provider-docs/docs/contribution/contribution-guidelines). For a fix to the maintained v1.10 line, follow the [backport instructions](docs/contribution-notes/backports.md).

### Differences in this repository

Roles, the fork-only workflow, E2E approval, reviews and releases follow the shared [Contribution Guidelines](https://sap.github.io/crossplane-provider-docs/docs/contribution/contribution-guidelines). This repository adds the following.

Every pull request needs a `release-notes/*` label, which sorts it into the release notes: `release-notes/new-feature`, `release-notes/bugfix`, `release-notes/dependencies` or `release-notes/ignore`. Contributors from forks can't set labels, so say in the pull request which one fits and a maintainer sets it. Until then, the required `release-note-missing-block` check fails. The `do-not-merge` label blocks the merge.

Renovate opens dependency PRs from its `renovate/*` branches in this repository. They go through the same reviews and checks.

E2E runs with BTP test credentials. The scheduled Long E2E Test and the E2E tests started by the Release workflow use `pr-e2e-no-approval` on `main` and `release/v1_10_x`. To run E2E locally, see [Local e2e test](DEVELOPER.md#local-e2e-test).

Maintainers dispatch **Publish Release Candidate** or **Release** in GitHub Actions from `main` or the maintenance branch `release/v1_10_x`.
