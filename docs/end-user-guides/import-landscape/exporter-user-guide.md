---
sidebar_position: 2
---

# BTP Resource Exporter User Guide

The BTP Resource Exporter is a CLI tool that generates Crossplane-compatible resource manifests from SAP Business Technology Platform (BTP). It allows you to export existing BTP resources into YAML manifests that can be managed by Crossplane.

## Table of Contents

- [Overview](#overview)
- [Prerequisites](#prerequisites)
- [Installation](#installation)
- [Environment Variables](#environment-variables)
- [Global Flags](#global-flags)
- [Commands](#commands)
  - [Completion Command](#completion-command)
  - [Login Command](#login-command)
  - [Export Command](#export-command)
- [Supported Resource Kinds](#supported-resource-kinds)
  - [Subaccount](#subaccount)
  - [Subaccount Trust Configuration](#subaccount-trust-configuration)
  - [Global Account Trust Configuration](#global-account-trust-configuration)
  - [Subscription](#subscription)
  - [Directory](#directory)
  - [Entitlement](#entitlement)
  - [Directory Entitlement](#directory-entitlement)
  - [Service Instance](#service-instance)
  - [Cloud Foundry Environment](#cloud-foundry-environment)
  - [Kyma Environment](#kyma-environment)
  - [Service Binding](#service-binding)
  - [Role Collection](#role-collection)
  - [Subaccount API Credential](#subaccount-api-credential)
- [Scope Selection and Directory Hierarchy](#scope-selection-and-directory-hierarchy)
- [Usage Examples](#usage-examples)
  - [Building the Exporter](#building-the-exporter)
  - [Interactive Mode](#interactive-mode)
  - [Non-Interactive Mode](#non-interactive-mode)
  - [Exporting Multiple Kinds](#exporting-multiple-kinds)
  - [Output to File](#output-to-file)
- [Reference Resolution](#reference-resolution)
- [Tips and Best Practices](#tips-and-best-practices)
- [Known Limitations](#known-limitations)
  - [`spec.forProvider.parameters` Is Always Null](#specforproviderparameters-is-always-null)
  - [`spec.forProvider.shared` Cannot Be Retrieved](#specforprovidershared-cannot-be-retrieved)
  - [Role Collection xsuaa Credentials Are Not Exported](#role-collection-xsuaa-credentials-are-not-exported)
- [Troubleshooting](#troubleshooting)
  - [Authentication Issues](#authentication-issues)
  - [Missing BTP CLI](#missing-btp-cli)
  - [No Resources Found](#no-resources-found)

## Overview

The exporter connects to your SAP BTP global account using the BTP CLI and retrieves resource information. It then converts this information into Crossplane resource manifests that can be applied to a Managed Control Plane cluster with the Crossplane BTP provider installed. The approach is based on the "[Import Existing Resources](https://docs.crossplane.io/v2.2/guides/import-existing-resources/)" Crossplane documentation.

**Key features:**
- Interactive and non-interactive modes
- Support for regex-based resource selection
- Inter-resource reference resolution
- Export to stdout or file

> [!TIP]
> While the exporter significantly accelerates the process of creating Crossplane manifests, **the generated output should be carefully reviewed before changing the management policy from `Observe` to something more permissive**. Pay special attention to fields under `spec.forProvider`, as they define the desired state of your resources. Depending on your requirements, to avoid faulty updates, you may need to correct values or add additional configuration that the exporter could not infer from the source system.

## Prerequisites

**Running the export tool**:

- **BTP CLI**: The `btp` command-line tool must be [installed](#missing-btp-cli) and available in your `$PATH` (or specify a custom path via `--btp-cli` or `$BTP_EXPORT_BTP_CLI_PATH`)
- **BTP Global Account**: Access credentials for a SAP BTP global account
- **Go**: Go 1.27.2 or later (only required when building or running from source)

> [!NOTE]
> A released `btp-exporter` binary is available for each provider release (see [Installation](#installation)). Some command examples in this guide also run the tool directly from source using `go run`, which is useful when working from a checkout of this repository.

**Applying the generated manifests**:

- **Crossplane BTP Provider**: A Crossplane BTP provider must be installed in your cluster
- **ProviderConfig**: Ensure that a default `ProviderConfig` is configured. The exported manifests do not explicitly reference a specific `ProviderConfig`, so the default one will be used when applying the generated manifests.
- **Permissions**: Ensure that the user configured in the `ProviderConfig` has the necessary permissions in the affected BTP subaccounts 

> [!NOTE]
> A remark on namespaces: The exporter does not assign namespaces to the generated manifests. But, some resources require an explicit namespace for `WriteConnectionSecretToReference`, which is currently set to "*default*". You may need to adjust this value before applying the manifests.

## Installation

Download the latest binary for your OS (linux or darwin) and architecture and install it as `btp-exporter`:

```bash
OS=$(uname -s | tr '[:upper:]' '[:lower:]') && \
ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/') && \
VERSION=$(curl -sLI -o /dev/null -w '%{url_effective}' https://github.com/SAP/crossplane-provider-btp/releases/latest | sed 's|.*/||') && \
curl -L -o btp-exporter \
  "https://github.com/SAP/crossplane-provider-btp/releases/download/${VERSION}/crossplane-provider-btp_exporter_${VERSION}_${OS}_${ARCH}" && \
chmod +x btp-exporter
```

Optionally, move the binary to a directory in your `$PATH` (e.g., `/usr/local/bin`):

```bash
sudo mv btp-exporter /usr/local/bin/btp-exporter
```

## Environment Variables

The following environment variables apply to all commands:

| Variable | Description | Required |
|----------|-------------|----------|
| `BTP_EXPORT_BTP_CLI_PATH` | Path to the BTP CLI binary. Default: `btp` in your `$PATH` | No |

## Global Flags

The following flags are available for all commands:

| Flag | Short | Description |
|------|-------|-------------|
| `--btp-cli <path>` | | Path to the BTP CLI binary. Default: `btp` in your `$PATH` |
| `--config <file>` | `-c` | Configuration file |
| `--help` | `-h` | Help for btp-exporter |
| `--verbose` | | Enable verbose logging output |

## Commands

### Completion Command

The `completion` command generates shell autocompletion scripts for btp-exporter for the specified shell.

> [!NOTE]
> See each subcommand's help for detailed instructions on how to use the generated script for your specific shell (e.g., `btp-exporter completion zsh --help`).

> [!NOTE]
> The completion scripts only work with binaries. The name of the binary must be "btp-exporter".

**Usage:**
```bash
btp-exporter completion [shell]
```

#### Available Subcommands

| Subcommand | Description |
|------------|-------------|
| `bash` | Generate the autocompletion script for bash |
| `fish` | Generate the autocompletion script for fish |
| `powershell` | Generate the autocompletion script for powershell |
| `zsh` | Generate the autocompletion script for zsh |

#### Completion Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--help` | `-h` | Help for completion |

---

### Login Command

The `login` command authenticates against a SAP BTP global account. Authentication is required before running the `export` command.

**Usage:**
```bash
go run github.com/sap/crossplane-provider-btp/cmd/exporter login [flags]
```

#### Login Environment Variables

| Variable | Description | Required |
|----------|-------------|----------|
| `BTP_EXPORT_USER_NAME` | User name to log in to a global account of SAP BTP | Yes*     |
| `BTP_EXPORT_PASSWORD` | User password to log in to a global account of SAP BTP | Yes*     |
| `BTP_EXPORT_GLOBAL_ACCOUNT` | The subdomain of the global account to export resources from | Yes**    |
| `BTP_EXPORT_BTP_CLI_SERVER_URL` | The URL of the BTP CLI server. Default: `https://cli.btp.cloud.sap` | No       |
| `BTP_EXPORT_IDP` | Origin of the custom identity provider, if configured for the global account | No       |

*\* Required in non-interactive mode unless provided via command-line flags*

*\*\* Required in non-interactive mode unless provided via command-line flags. Same applies for use with `--sso`*

#### Login Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--username <user>` | `-u` | User name to log in to a global account of SAP BTP, usually an e-mail address |
| `--password <password>` | `-p` | User password (see [BTP CLI documentation](https://help.sap.com/docs/btp/btp-cli-command-reference/btp-login) for recommendations) |
| `--subdomain <subdomain>` | | The subdomain of the global account to export resources from. Can be found in BTP Cockpit |
| `--url <url>` | | The URL of the BTP CLI server. Default: `https://cli.btp.cloud.sap` |
| `--idp <idp>` | | Origin of the custom identity provider, if configured for the global account |
| `--sso` | | Opens a browser for single sign-on |

#### Login Examples

```bash
# Login with username and password
go run github.com/sap/crossplane-provider-btp/cmd/exporter login --username user@example.com --password mypassword --subdomain my-global-account

# Login with SSO (opens browser)
go run github.com/sap/crossplane-provider-btp/cmd/exporter login --subdomain my-global-account-guid --sso

# Login with custom identity provider
go run github.com/sap/crossplane-provider-btp/cmd/exporter login --username user@example.com --subdomain my-global-account-guid --idp my-custom-idp

# Login interactively (prompts for credentials, if no environment variables are set, otherwise just logs in)
go run github.com/sap/crossplane-provider-btp/cmd/exporter login
```

> [!NOTE]
> The login session is managed by the BTP CLI. Once authenticated, subsequent `export` commands will use the existing session until it expires or you log out.

---

### Export Command

The `export` command generates Crossplane-compatible resource manifests from the connected BTP global account.

**Usage:**
```bash
go run github.com/sap/crossplane-provider-btp/cmd/exporter export [flags]
```

#### Export Environment Variables

| Variable | Description | Required |
|----------|-------------|----------|
| `RESOLVE_REFERENCES` | Enable inter-resource reference resolution (true/false) | No |

#### Export Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--kind <kinds>` | | Comma-separated list of resource kinds to export |
| `--resolve-references` | `-r` | Resolve inter-resource references (use resource names instead of IDs) |
| `-o <file>` | | Output file path. If not specified, output is written to stdout |

## Supported Resource Kinds

### Subaccount

Exports BTP subaccount resources.

**Kind name:** `subaccount`

**CLI flag:** `--subaccount <value>`

**Selection criteria:**
- BTP subaccount ID (exact match)
- Regex expression matching a subaccount display name

> [!NOTE]
> The `--subaccount` flag selects from the list of **authorized subaccounts**.
> The subaccount is the single entrypoint for an export; the directories above
> the selected subaccount are derived automatically from the global account
> hierarchy. See [Scope Selection and Directory Hierarchy](#scope-selection-and-directory-hierarchy)
> for details.

**Example:**
```bash
# Export a specific subaccount by ID
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind subaccount --subaccount ec1cde20-1411-44b9-b092-9da6d7ebf99f

# Export all subaccounts matching a pattern
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind subaccount --subaccount '.*dev.*'
```

---

### Directory Entitlement

Exports service plan entitlements assigned to directories using `btp list accounts/entitlement --directory <GUID>`.

**Kind name:** `directoryentitlement`

**CLI flags:**
| Flag | Description |
|------|-------------|
| `--subaccount <value>` | Source subaccount ID or name regex; its ancestor directories define the export scope |
| `--directory <value>` | Optional filter for ancestor directories by ID or display-name regex |
| `--directoryentitlement <value>` | Exact compound ID (`directoryID/serviceName/planName`) or regex matching `serviceName/planName` |

Omit `--directoryentitlement` for interactive entitlement selection, or use `'.*'` to export every plan in the specified directories.

**Notes:**
- Only the directory's own `entitledServices` are exported; allocations to child subaccounts/directories in `assignedServices` are excluded.
- Numeric plan categories (`SERVICE`, `QUOTA_BASED_APPLICATION`, `PLATFORM`, `ENVIRONMENT`) preserve `amount` and available `autoDistributeAmount`, including zero values. Non-numeric plans omit these fields because numeric quota is not applicable. `autoAssign` and the plan's unique identifier are preserved.
- `distribute` is omitted because the CLI does not expose this write-time action. Add it explicitly if you want to distribute entitlements to existing subaccounts when enabling management.
- Manifests use `spec.forProvider.directoryId` by default. With `--resolve-references`, they use `directoryRef.name` matching the exported Directory resource name instead. If resolution fails, the ID is retained and a warning is added.
- `--all` includes this kind and exports entitlements for the source subaccount's ancestor directories without requiring `--directory`.

**Example:**
```bash
go run ./cmd/exporter export \
  --kind directoryentitlement \
  --subaccount '<subaccount-guid>' \
  --directory '^My Directory$' \
  --directoryentitlement '.*' \
  --resolve-references \
  -o directory-entitlements.yaml
 ```
### Subaccount Trust Configuration

Exports trust configurations from selected subaccounts using `btp list security/trust --subaccount <ID>`.

**Kind name:** `subaccounttrustconfiguration`

**CLI flag:** `--subaccounttrustconfiguration <value>`

**Selection criteria:**
- Compound ID: `subaccountID/origin` (exact match)
- Regex matching the origin key, such as `^sap\.custom$`
- Omit the flag for interactive selection. `--all` also includes this kind.

**Notes:**
- Manifests use `managementPolicies: [Observe]` and external names of `subaccountID/origin`.
- The exporter maps the identity provider, domain, name, description, login link text, status, user-logon flag, and shadow-user flag from the list response. String booleans are parsed explicitly; missing flags remain unset and malformed values produce a commented warning manifest rather than silently becoming `false`.
- Empty optional text fields are omitted.
- Trusts inherited from the global account are **excluded** from this kind. The subaccount list returned by `btp list security/trust --subaccount <ID>` includes every global-account trust (read-only, same origin key) alongside subaccount-native trusts. The exporter looks up the global trust origins once (via `btp list security/trust`) and skips any subaccount entry whose origin matches, so each trust is exported exactly once — global trusts as `globalaccounttrustconfiguration`, and only subaccount-native trusts here.
- The built-in platform trust (`sap.default`, which has no identity provider) is **excluded** from both this kind and `globalaccounttrustconfiguration`. It is platform-wide and not an exportable resource; the exporter detects it by an empty `identityProvider`.
- Protocol, trust type, and read-only indicators are observation fields, not configurable CR parameters, and are not copied to `forProvider`.
- Review trust settings carefully before enabling management. The built-in `sap.default` trust cannot be deleted, and changing login settings can affect access.
- By default, manifests use `subaccountId`. With `--resolve-references`, they use `subaccountRef` with the name generated by the Subaccount exporter. The referenced Subaccount CR must exist; use `--kind subaccount,subaccounttrustconfiguration` to include it in the output.

**Example:**
```bash
go run ./cmd/exporter export \
  --kind subaccounttrustconfiguration \
  --subaccount '<subaccount-guid>' \
  --subaccounttrustconfiguration '.*' \
  -o trusts.yaml
```

**Manual verification:** compare the manifest against the detailed response for the same origin:
```bash
btp --format json get security/trust '<origin>' --subaccount '<subaccount-guid>'
```
The CLI fields `linkTextForUserLogon`, `availableForUserLogon`, and `createShadowUsersDuringLogon` map to CR fields `linkText`, `availableForUserLogon`, and `autoCreateShadowUsers`, respectively.

---

### Global Account Trust Configuration

Exports trust configurations established at the global account level using `btp list security/trust` (no `--subaccount` scope). These trusts are inherited by every subaccount in the global account; the Subaccount Trust Configuration exporter deliberately skips those inherited copies so each trust is exported exactly once.

**Kind name:** `globalaccounttrustconfiguration`

**CLI flag:** `--globalaccounttrustconfiguration <value>`

**Selection criteria:**
- Origin key (exact match), such as `sap.custom`
- Regex matching the origin key, such as `^sap\.custom$`
- Omit the flag for interactive selection. `--all` also includes this kind.

**Notes:**
- Manifests use `managementPolicies: [Observe]` and an external name equal to the origin key.
- The exporter maps the origin, name, description, domain, identity provider, and shadow-user flag from the list response. The shadow-user string boolean is parsed explicitly; a missing flag remains unset and a malformed value produces a commented warning manifest rather than silently becoming `false`.
- Empty optional text fields are omitted.
- The built-in platform trust (`sap.default`, which has no identity provider) is **excluded**: it is platform-wide and not an exportable resource. Only custom identity provider federations are exported.
- The global trust has no subaccount, login link text, or user-logon flag — those fields exist only on subaccount trusts and are not part of this CR.
- Protocol, trust type, status, and read-only indicators are observation fields, not configurable CR parameters, and are not copied to `forProvider`.

**Example:**
```bash
go run ./cmd/exporter export \
  --kind globalaccounttrustconfiguration \
  --globalaccounttrustconfiguration '.*' \
  -o global-trusts.yaml
```

**Manual verification:** compare the manifest against the detailed response for the same origin:
```bash
btp --format json get security/trust '<origin>'
```

### Subscription

Exports existing application subscriptions from selected BTP subaccounts.

**Kind name:** `subscription`

**CLI flag:** `--subscription <value>`

**Selection criteria:**
- BTP subscription GUID (exact match)
- Regex expression matching the technical `appName` or `planName`

**Notes:**
- Applications in `NOT_SUBSCRIBED` state are excluded.
- For selected applications reporting `supportsGetParameters: true`, the exporter retrieves parameters with `btp get accounts/subscription --show-parameters true` and includes them in `spec.forProvider.parameters`. This requires one additional CLI call per supported subscription.
- If parameter retrieval is unsupported or fails, parameters remain `null`. Retrieval failures produce a warning and the subscription is still exported.


**Example:**
```bash
# Export a specific subscription by subscription ID
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind subscription \
  --subscription <subscription-id> \
  --resolve-references
# Export all subscriptions from one subaccount
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind subscription \
  --subaccount <subaccount-id> \
  --subscription '.*'
```

### Directory

Exports the BTP directories **above** the selected subaccount(s), preserving the
parent/child hierarchy.

**Kind name:** `directory`

**CLI flag:** `--directory <value>` (optional)

**Selection criteria:**
- The candidate set is always **derived** from the selected subaccount(s): for
  each selected subaccount, the exporter walks the global account hierarchy
  upward and collects every ancestor directory between the subaccount and the
  global account.
- `--directory` optionally **narrows** that derived set. A value matches a
  derived directory by:
  - BTP directory GUID (exact match), or
  - a regex expression matching a directory display name.
- When `--directory` is omitted, every derived ancestor directory is exported.
  The flag never prompts: the subaccount is the single entrypoint, so directories
  outside the selected subaccount's ancestry are never pulled in.

**Notes:**
- Given the hierarchy `dir1 → dir2`, `{dir3 → sa1}`, selecting `sa1` exports
  `sa1` and its ancestor directory `dir3` (and `dir3`'s ancestors, if any). When
  several subaccounts are selected, their ancestor directories are deduplicated.
- Because `--directory` only filters the derived ancestors, a value that matches
  no ancestor of the selected subaccount(s) yields no directories (not an error).
- The directory hierarchy is preserved: when `--resolve-references` is set, a
  directory whose parent is another **exported** directory references that
  parent's resource name via `directoryRef`. Directories parented directly by
  the global account carry no `directoryRef`.

**Example:**
```bash
# Export a subaccount together with all its ancestor directories, references resolved
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind subaccount,directory \
  --subaccount <subaccount-guid> \
  --resolve-references

# Narrow the exported directories to a single ancestor (by GUID or name regex)
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind directory \
  --subaccount <subaccount-guid> \
  --directory <directory-guid-or-name-regex>
```

---

### Entitlement

Exports BTP service plan entitlements assigned to subaccounts.

**Kind name:** `entitlement`

**CLI flags:**
| Flag | Description |
|------|-------------|
| `--entitlement <value>` | Service plan name or regex expression to match |
| `--entitlement-auto-assigned` | Include service plans that are automatically assigned to all subaccounts |

**Selection criteria:**
- Service plan name pattern (regex)

**Example:**
```bash
# Export entitlements matching a pattern from all subaccounts
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind entitlement --subaccount '.*' --entitlement '.*postgre.*'

# Interactive selection, includes auto-assigned entitlements
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind entitlement --entitlement-auto-assigned
```

---

### Service Instance

Exports BTP service instances.

**Kind name:** `serviceinstance`

**CLI flag:** `--serviceinstance <value>`

**Selection criteria:**
- Service instance ID (exact match)
- Regex expression matching service instance name

**Notes:**
- When exporting service instances, the exporter automatically exports prerequisite resources such as Service Manager instances
- If a service instance is an instance of Cloud Management or Service Manager, it will be exported as a `CloudManagement` or `ServiceManager` resource respectively

**Example:**
```bash
# Export service instances interactively with reference resolution
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind serviceinstance --resolve-references

# Export service instances matching a pattern
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind serviceinstance --serviceinstance '.*-destination-.*'
```

---

### Cloud Foundry Environment

Exports Cloud Foundry environment instances from BTP subaccounts.

**Kind name:** `cloudfoundry-environment`

**CLI flag:** `--cloudfoundry-environment <value>`

**Selection criteria:**
- CF environment ID (exact match)
- Regex expression matching CF environment name

**Notes:**
- When exported, prerequisite resources (Cloud Management etc.) are automatically included

**Example:**
```bash
# Export Cloud Foundry environments
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind cloudfoundry-environment
```

---

### Kyma Environment

Exports Kyma environment instances from BTP subaccounts.

**Kind name:** `kyma-environment`

**CLI flag:** `--kyma-environment <value>`

**Selection criteria:**
- Kyma environment ID (exact match)
- Regex expression matching Kyma environment name

**Notes:**
- When exported, prerequisite resources (Cloud Management etc.) are automatically included

**Example:**
```bash
# Export a specific Kyma environment from a subaccount with reference resolution
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
--kind kyma-environment \
--subaccount <environment-id> \
--resolve-references

# Export Kyma environments interactively
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
--kind kyma-environment
```

---

### Service Binding

Exports BTP service bindings from subaccounts.

**Kind name:** `servicebinding`

**CLI flag:** `--servicebinding <value>`

**Selection criteria:**
- Service binding ID (exact match)
- Regex expression matching service binding name

**Notes:**
- When exporting service bindings, the exporter automatically exports the associated service instance as a prerequisite resource

**Example:**
```bash
# Export service bindings interactively to a file
go run github.com/sap/crossplane-provider-btp/cmd/exporter export --kind servicebinding -o output.yaml
```

---

### Role Collection

Exports BTP role collections from the selected subaccount(s).

**Kind name:** `role-collection`

**CLI flag:** `--role-collection <value>`

**Selection criteria:**
- Regex expression matching the role collection name

> [!NOTE]
> Role collections are enumerated from the subaccounts selected via
> `--subaccount` (the single entrypoint for an export). A role collection has no
> GUID of its own — its name is only unique within its parent subaccount — so
> selection is by name regex rather than by ID. When `--role-collection` is
> omitted, the exporter lets you choose interactively which role collections of
> the selected subaccount(s) to export.

**Notes:**
- The exported `RoleCollection` carries its role references in
  `spec.forProvider.roleReferences`, resolved from the source role collection.
- xsuaa credentials for the parent subaccount are **not** exported. The resource
  is emitted with an empty `subaccountApiCredentialRef` and a TODO warning
  comment; you must supply credentials before applying it. See
  [Role Collection xsuaa Credentials Are Not Exported](#role-collection-xsuaa-credentials-are-not-exported).

**Example:**
```bash
# Export all role collections from a subaccount
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind role-collection \
  --subaccount <subaccount-id>

# Export role collections matching a pattern
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind role-collection \
  --subaccount <subaccount-id> \
  --role-collection '.*Administrator.*'
```

---

### Subaccount API Credential

Exports the API credentials of the selected subaccount(s) using `btp list security/api-credential --subaccount <ID>`.

**Kind name:** `subaccount-api-credential`

**CLI flag:** `--subaccount-api-credential <value>`

**Selection criteria:**
- Compound ID: `subaccountID/name` (exact match)
- Regex expression matching the credential name
- Omit the flag for interactive selection. `--all` also includes this kind.

**Notes:**
- Manifests use `managementPolicies: [Observe]` and external names of `subaccountID/name`.
- **Only metadata is exported.** The list response and the exported manifest carry the credential name, the read-only flag, and the subaccount reference. No secret material (client secret, RSA private key) is read or written. To use the credential, create a new one or manage it with a non-observe policy, which mints a fresh secret into the connection secret.
- By default, manifests use `subaccountId`. With `--resolve-references`, they use `subaccountRef` with the name generated by the Subaccount exporter. The referenced Subaccount CR must exist. Use `--kind subaccount,subaccount-api-credential` to include it in the output.
- This kind is a reference target for `RoleCollection` (see [Role Collection xsuaa Credentials Are Not Exported](#role-collection-xsuaa-credentials-are-not-exported)). Export both kinds together to resolve that reference.

**Example:**
```bash
# Export all API credentials from a subaccount
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind subaccount-api-credential \
  --subaccount <subaccount-id>

# Export API credentials matching a pattern, references resolved
go run github.com/sap/crossplane-provider-btp/cmd/exporter export \
  --kind subaccount,subaccount-api-credential \
  --subaccount <subaccount-id> \
  --subaccount-api-credential '.*' \
  --resolve-references
```

## Scope Selection and Directory Hierarchy

The **subaccount is the single entrypoint** for an export. The `--subaccount`
flag selects from the list of authorized subaccounts; the directories above the
selected subaccount are then **derived** from the global account hierarchy. The
`directory` kind has no entrypoint selector of its own — the optional
`--directory` flag only narrows the derived ancestors (see
[Directory](#directory)); it never selects directories outside the selected
subaccount's ancestry.

**Upward derivation.** For each selected subaccount, the exporter walks the
global account hierarchy *upward*, collecting every ancestor directory between
the subaccount and the global account. Given this hierarchy:

```
Global Account
├─ Subaccount-A
└─ Dir-1
   ├─ Subaccount-B
   └─ Dir-1_1
      ├─ Subaccount-C
      └─ Subaccount-D
```

selecting `Subaccount-C` derives the ancestor directories `Dir-1_1` and `Dir-1`.
Selecting `Subaccount-A` derives no directories (it is parented directly by the
global account). When several subaccounts are selected, their ancestor
directories are deduplicated, so each directory is exported exactly once.

**What each kind exports from the selection:**
- `--kind subaccount` emits a `Subaccount` CR for every selected subaccount.
- `--kind directory` emits a `Directory` CR for every derived ancestor directory,
  optionally narrowed by `--directory` (see [Directory](#directory)).

To capture the subaccount together with its directory chain as CRs, request both
kinds together: `--kind subaccount,directory`.

**Hierarchy preservation (with `--resolve-references`).** Parent relationships
are resolved to Kubernetes resource-name references among the exported set:

- A `Directory` whose parent is another exported directory gets a `directoryRef`
  pointing at the parent `Directory` CR.
- A `Subaccount` whose parent is a derived directory gets a `directoryRef`
  pointing at that `Directory` CR.
- Entities parented directly by the global account carry no `directoryRef`.

> [!NOTE]
> Because directories are derived from the selected subaccount, the full ancestor
> chain is part of the exported set when `--kind directory` is included **and**
> `--directory` is not used to narrow it, so parent references resolve. If you
> narrow the set with `--directory` and drop a directory that is the parent of
> another exported directory, that child's `directoryRef` cannot resolve and the
> resource is emitted with a warning comment instead. If you export
> `--kind subaccount` on its own (without `directory`), a subaccount's
> `directoryRef` still resolves to the ancestor directory's resource name even
> though no `Directory` CR is emitted; add `--kind directory` if you also want
> those `Directory` CRs in the output.

## Usage Examples

### Building the Exporter

To build the exporter binary locally, you can use one of the following methods:

**Using Go directly:**
```bash
# Build the exporter binary
go build -o btp-exporter github.com/sap/crossplane-provider-btp/cmd/exporter
```

**Using Make:**
```bash
# Build all project binaries (including the exporter)
make go.build

# The exporter binary will be located at:
# _output/bin/<platform>/exporter
# 
# Rename and move to your desired location:
mv _output/bin/$(go env GOOS)_$(go env GOARCH)/exporter ./btp-exporter
```

After building, you can run the exporter using:
```bash
./btp-exporter --help
```

### Interactive Mode

In interactive mode, the exporter prompts you to select resources from available options. This is useful for exploring available resources.

```bash
# Export subaccounts interactively (prompts for selection)
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export --kind subaccount

# Export entitlements interactively
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export --kind entitlement

# Export service instances interactively with reference resolution
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export --kind serviceinstance --resolve-references
```

### Non-Interactive Mode

In non-interactive mode, you specify selection criteria via command-line flags or regex patterns.

```bash
# Export a specific subaccount by ID
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export \
  --kind subaccount \
  --subaccount ec1cde20-1411-44b9-b092-9da6d7ebf99f

# Export all entitlements matching a pattern from all subaccounts
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export \
  --kind entitlement \
  --subaccount '.*' \
  --entitlement '.*postgre.*' \
  --resolve-references
```

### Exporting Multiple Kinds

You can export multiple resource kinds in a single command by specifying a comma-separated list.

```bash
# Export subaccounts and Cloud Foundry environments together
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export \
  --kind subaccount,cloudfoundry-environment \
  --resolve-references \
  -o output.yaml

# Export a directory subtree as CRs: the directory and its sub-directories plus
# every descendant subaccount, with the hierarchy resolved via references
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export \
  --kind subaccount,directory \
  --subaccount <directory-guid> \
  --resolve-references \
  -o output.yaml
```

### Output to File

Use the `-o` flag to write the generated manifests to a file instead of stdout.

```bash
# Export service instances to a file
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export \
  --kind serviceinstance \
  --resolve-references \
  -o output.yaml

# Export multiple kinds to a single file
go run github.com/sap/crossplane-provider-btp/cmd/exporter --verbose export \
  --kind subaccount,entitlement,serviceinstance \
  --resolve-references \
  -o output.yaml
```

## Reference Resolution

When the `--resolve-references` (or `-r`) flag is enabled, the exporter generates manifests that use Kubernetes resource references instead of hardcoded IDs. This is recommended for:

- Maintaining relationships between resources
- Enabling Crossplane to manage resource dependencies
- Making manifests more portable and readable

**Without reference resolution:**
```yaml
spec:
  forProvider:
    subaccountId: ec1cde20-1411-44b9-b092-9da6d7ebf99f
```

**With reference resolution:**
```yaml
spec:
  forProvider:
    subaccountIdRef:
      name: my-subaccount
```

## Tips and Best Practices

1. **Start with verbose mode**: Use `--verbose` to see detailed logging and understand what the exporter is doing.

2. **Use interactive mode first**: When exploring a new BTP account, start with interactive mode to discover available resources.

3. **Enable reference resolution**: Use `--resolve-references` for production exports to maintain proper resource relationships.

4. **Export in stages**: For complex environments, export resources subaccount by subaccount and kind by kind to review and customize each manifest.

5. **Use regex patterns carefully**: Regex patterns are applied to resource display names. Test your patterns to ensure they match expected resources.

## Known Limitations

### `spec.forProvider.parameters` Is Always Null

**Affected kinds:** `serviceinstance`, `servicebinding`

The `spec.forProvider.parameters` field is always exported as `null`. The BTP CLI does not return the configuration parameters that were supplied when the service instance or service binding was originally created.

**Workaround:** Review the exported manifests and manually add the `parameters` field with the appropriate values before applying the manifests to the cluster.

---

### `spec.forProvider.shared` Cannot Be Retrieved

**Affected kinds:** `serviceinstance`

The `spec.forProvider.shared` field cannot be populated during export. The BTP CLI does not expose whether a service instance is shared.

**Workaround:** Review the exported manifests and manually set the `shared` field to the correct value before applying the manifests to the cluster.

---

### Role Collection xsuaa Credentials Are Not Exported

**Affected kinds:** `role-collection`

A `RoleCollection` needs xsuaa credentials for its parent subaccount to be reconciled, supplied **either** inline via `spec.apiCredentials` **or** by reference via `spec.subaccountApiCredentialRef` (pointing at a `SubaccountApiCredential` resource). Exactly one of the two is required. The exporter does not wire this up automatically: the source system does not expose the credential secret, and the exporter does not set `subaccountApiCredentialRef` on the RoleCollection. The resource is therefore emitted with an empty `subaccountApiCredentialRef` and a TODO warning comment.

**Workaround:** Before applying the manifest (and before changing the management policy away from `Observe`), supply the credentials in one of two ways:
- set `spec.apiCredentials` with a credential source and selectors for the subaccount, or
- point `spec.subaccountApiCredentialRef.name` at a `SubaccountApiCredential` for the subaccount. You can export the existing ones with `--kind subaccount-api-credential` (see [Subaccount API Credential](#subaccount-api-credential)), but note the exported credential carries `readOnly: true` metadata only. A RoleCollection needs a writable credential (`readOnly: false`), so you may need to create one rather than reuse an exported read-only entry.

Leaving both unset makes the resource fail to reconcile.

---

## Troubleshooting

### Authentication Issues

If you encounter unclear failures with the `export` command:
- Access BTP with BTP CLI and check, if there is an active session
- Log in with the `login` command
- Check if the user has necessary permissions in affected subaccounts, Cloud Foundry organizations etc.

If you encounter failures with the `login` command:
- Check the values of the respective environment variables or command-line flags
- Verify your username and password
- Check that the global account subdomain is correct
- If you have enabled 2-Factor-Authentication, append your token to your password as per [btp login documentation](https://help.sap.com/docs/btp/btp-cli-command-reference/btp-login)
- If using a custom IDP, ensure the `--idp` flag is set correctly

### Missing BTP CLI

If the exporter cannot find the BTP CLI:
- Install the BTP CLI from [SAP Development Tools](https://tools.hana.ondemand.com/#cloud)
- Add the BTP CLI to your `$PATH`
- Or specify the path explicitly with `--btp-cli /path/to/btp`

### No Resources Found

If no resources are returned:
- Verify you have access to the specified subaccounts
- Check that your regex patterns are correct
