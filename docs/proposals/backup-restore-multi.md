# Proposal: Multi-Repository Backup and Restore

## Overview

Building upon the single-repository backup and restore functionality, this proposal extends `oras backup` and `oras restore` to support multi-repository operations across one or more registries. This enhancement enables users to backup artifacts from multiple repositories, in the same registry or in different registries, into a single OCI image layout, and restore them to one or more target registries with flexible repository mapping capabilities.

Multi-repository support addresses enterprise scenarios where users need to:
- Create unified backups spanning multiple related repositories (e.g., all microservices for an application)
- Package artifacts from several registries (e.g., Docker Hub, GHCR and a private registry) into one archive for air-gapped transfer ([#1893](https://github.com/oras-project/oras/issues/1893))
- Migrate selected repositories between environments
- Reorganize repository structures during restoration (e.g., consolidating scattered repos, changing naming conventions)
- Backup specific sets of repositories for disaster recovery

Every backup records the full reference (`<registry>/<repository>:<tag>`) of each artifact, so a backup always says where its contents came from. See [Backup Format and Annotations](#backup-format-and-annotations).

**Out of Scope:** Backing up an entire registry (all repositories) is not supported. For registry-wide backup and replication, use registry-native features (e.g., Harbor replication, ACR geo-replication) or vendor-specific backup tools. Multi-repository backup should be used for intentional, bounded operations where users specify exactly which repositories to backup.

This proposal keeps existing `oras backup` command lines working, except those that use a removed registry flag, and keeps earlier backups restorable, while introducing intuitive, human-centric syntax for multi-repository workflows. `oras restore` changes how its target argument is interpreted (see [Backward Compatibility](#backward-compatibility)).

> [!NOTE]
> The console output in this proposal illustrates the information each command reports. The exact wording and layout are those of the implementation.

## Design Principles

1. **Backward Compatibility**: Existing `oras backup` command lines continue to work unless they use a removed registry flag (see [Removed Flags](#removed-flags)), and backups created by earlier versions can still be restored (see [Backward Compatibility](#backward-compatibility))
2. **Progressive Disclosure**: Simple cases remain simple; complexity is introduced only when needed
3. **Consistency**: Multi-repository syntax follows established patterns from single-repository design
4. **Flexibility**: Support for repository mapping and restructuring during restore
5. **Safety**: Clear validation and dry-run capabilities to prevent accidental operations

## Multi-Repository Backup

### Basic Syntax

Multi-repository backup accepts multiple repository references, from one or more registries, allowing users to backup artifacts from different repositories into a single OCI layout.

**Syntax:**
```bash
oras backup [flags] --output <path> <registry1>/<repo1>[:<tags>] <registry2>/<repo2>[:<tags>] ...
```

Where each repository reference follows the format:
```
<registry>/<repository>[:<tag1>[,<tag2>...]]
```

References may point to different registries. See [Authentication Handling](#authentication-handling) for how credentials and connection settings are configured for each registry.

### Behavior

- **Multiple registries**: Repository references may come from different registries
- **Full references**: Every tag is recorded in `index.json` as `<registry>/<repository>:<tag>`, so repositories with the same path on different registries do not collide in the backup
- **All tags**: If no tags specified for a repository, all tags in that repository are backed up
- **Selective tags**: Tags can be specified per repository using comma-separated list
- **Deduplication**: Blobs are deduplicated across all repositories and registries in the backup
- **Referrers**: `--include-referrers` keeps each repository's referrers with that repository (see [Referrer Lists](#referrer-lists-referrers-tag-schema))
- **No global registry flags**: Credential, TLS, header and distribution-spec flags are removed, because one value cannot say which registry it applies to. Credentials and connection settings come from per-registry configuration (see [Authentication Handling](#authentication-handling))

### Examples

#### Example 1: Backup Multiple Repositories from Same Registry

Backup multiple utility images from Docker Hub:

```bash
oras backup --output base-images.tar \
  docker.io/library/busybox:1.36.1 \
  docker.io/library/alpine:3.19.0 \
  docker.io/library/nginx:1.25-alpine
```

**Output:**
```console
Found 3 repository(ies) with 3 tag(s):
  - docker.io/library/busybox: 1.36.1
  - docker.io/library/alpine: 3.19.0
  - docker.io/library/nginx: 1.25-alpine

Backing up docker.io/library/busybox:1.36.1...
✓ Pulled application/vnd.oci.image.index.v1+json                            9.31/9.31 KB 100.00%  41ms
✓ Pulled application/vnd.oci.image.manifest.v1+json                           610/610  B 100.00%  38ms
✓ Pulled application/vnd.oci.image.config.v1+json                             459/459  B 100.00%   6ms
✓ Pulled application/vnd.oci.image.layer.v1.tar+gzip                        2.11/2.11 MB 100.00%    3s
Pulled tag 1.36.1 with 0 referrer(s)

Backing up docker.io/library/alpine:3.19.0...
✓ Pulled application/vnd.docker.distribution.manifest.list.v2+json            1.6/1.6 KB 100.00%  36ms
✓ Pulled application/vnd.docker.distribution.manifest.v2+json                 528/528  B 100.00%  41ms
✓ Pulled application/vnd.docker.container.image.v1+json                     1.44/1.44 KB 100.00%   6ms
✓ Pulled application/vnd.docker.image.rootfs.diff.tar.gzip                  3.19/3.19 MB 100.00%   11s
Pulled tag 3.19.0 with 0 referrer(s)

Backing up docker.io/library/nginx:1.25-alpine...
✓ Pulled application/vnd.docker.distribution.manifest.list.v2+json            1.8/1.8 KB 100.00%  38ms
✓ Pulled application/vnd.docker.distribution.manifest.v2+json                 1.5/1.5 KB 100.00%  42ms
✓ Pulled application/vnd.docker.container.image.v1+json                     8.14/8.14 KB 100.00%  12ms
✓ Pulled application/vnd.docker.image.rootfs.diff.tar.gzip                  9.56/9.56 MB 100.00%   18s
Pulled tag 1.25-alpine with 0 referrer(s)

Exporting to base-images.tar
Exported to base-images.tar (42.8 MB)
Successfully backed up 3 tag(s) from 3 repository(ies) in 52s.
```

#### Example 2: Backup Specific Tags from Multiple Repositories

Backup specific version tags from different base images:

```bash
oras backup --output versioned-bases.tar \
  docker.io/library/alpine:3.18.0,3.19.0 \
  docker.io/library/busybox:1.35.0,1.36.1 \
  docker.io/library/redis:7.2-alpine
```

**Output:**
```console
Found 3 repository(ies) with 5 tag(s):
  - docker.io/library/alpine: 3.18.0, 3.19.0
  - docker.io/library/busybox: 1.35.0, 1.36.1
  - docker.io/library/redis: 7.2-alpine

Backing up artifacts...
✓ Pulled docker.io/library/alpine:3.18.0 with 0 referrer(s)
✓ Pulled docker.io/library/alpine:3.19.0 with 0 referrer(s)
✓ Pulled docker.io/library/busybox:1.35.0 with 0 referrer(s)
✓ Pulled docker.io/library/busybox:1.36.1 with 0 referrer(s)
✓ Pulled docker.io/library/redis:7.2-alpine with 0 referrer(s)

Exporting to versioned-bases.tar
Exported to versioned-bases.tar (98.5 MB)
Successfully backed up 5 tag(s) from 3 repository(ies) in 1m 15s.
```

#### Example 3: Backup from Multiple Registries

Backup an application's dependencies from Docker Hub, GHCR and a private registry into one archive:

```bash
oras backup --output app-deps.tar \
  docker.io/library/nginx:1.25-alpine \
  docker.io/library/redis:7.2-alpine \
  ghcr.io/oras-project/oras:v1.1.0 \
  registry.mycompany.com/apps/frontend:v2.0
```

**Output:**
```console
Found 4 repository(ies) from 3 registry(ies) with 4 tag(s):
  docker.io
    - library/nginx: 1.25-alpine
    - library/redis: 7.2-alpine
  ghcr.io
    - oras-project/oras: v1.1.0
  registry.mycompany.com
    - apps/frontend: v2.0

Backing up artifacts...
✓ Pulled docker.io/library/nginx:1.25-alpine with 0 referrer(s)
✓ Pulled docker.io/library/redis:7.2-alpine with 0 referrer(s)
✓ Pulled ghcr.io/oras-project/oras:v1.1.0 with 0 referrer(s)
✓ Pulled registry.mycompany.com/apps/frontend:v2.0 with 0 referrer(s)

Exporting to app-deps.tar
Exported to app-deps.tar (87.3 MB)
Successfully backed up 4 tag(s) from 4 repository(ies) across 3 registry(ies) in 48s.
```

## Multi-Repository Restore

### Basic Syntax

Multi-repository restore supports several modes to accommodate different use cases:

**Mode 1: Direct Restore (Same Structure)**
```bash
oras restore [flags] --input <path> <target-registry>[/<namespace>]
```

**Mode 2: Selective Restore**
```bash
oras restore [flags] --input <path> --include <pattern> [--include <pattern>...] <target-registry>[/<namespace>]
```

**Mode 3: Restore with Rules**
```bash
oras restore [flags] --input <path> --rules <rules-file>
```

### Behavior

- **All repositories**: If only a target registry (optionally with a namespace) is specified, all repositories from the backup are restored under it
- **Target only**: The positional argument says only where artifacts go. It never carries a tag or digest; `oras restore --input backup.tar registry.mycompany.com/mirror:v1` is rejected, because `:v1` would read as a destination tag
- **Selective repositories and tags**: What to restore is chosen with `--include` patterns that match the source references in the backup, never with the target argument
- **Repository mapping**: Complex mappings via rules file
- **Name preservation**: By default, repository paths and tags from the backup are preserved; only the source registry host is replaced by the target
- **Flexible targets**: Can restore to different registries than original backup source
- **Consistent targets**: A single positional argument is always `<target-registry>[/<namespace>]`, however many repositories the backup holds. A backup containing only `docker.io/library/redis` restores to `<target>/library/redis`, the same place it would go in a multi-repository backup. To restore under a different repository name, use a rules file (Mode 3); simpler renaming may be added later
- **Collision detection**: Before anything is pushed, restore checks that no two source repositories map to the same target repository (see [Restoring Backups from Multiple Registries](#restoring-backups-from-multiple-registries))

### Restore Modes

#### Mode 1: Direct Restore to Target Registry

Restore all backed-up repositories to a target registry, preserving original repository paths:

```bash
oras restore --input base-images.tar registry.mycompany.com
```

**Behavior:**
- `docker.io/library/busybox` → `registry.mycompany.com/library/busybox`
- `docker.io/library/alpine` → `registry.mycompany.com/library/alpine`
- `docker.io/library/nginx` → `registry.mycompany.com/library/nginx`

**Output:**
```console
Loaded backup archive: base-images.tar (42.8 MB)
Found 3 repository(ies) with 3 tag(s):
  - docker.io/library/busybox: 1.36.1
  - docker.io/library/alpine: 3.19.0
  - docker.io/library/nginx: 1.25-alpine

Restoring to registry.mycompany.com...
✓ Pushed application/vnd.oci.image.layer.v1.tar+gzip                        2.11/2.11 MB 100.00%    4s
✓ Pushed application/vnd.oci.image.manifest.v1+json                           610/610  B 100.00%  52ms
Restored registry.mycompany.com/library/busybox:1.36.1 with 0 referrer(s)

✓ Pushed application/vnd.docker.image.rootfs.diff.tar.gzip                  3.19/3.19 MB 100.00%    6s
✓ Pushed application/vnd.docker.distribution.manifest.v2+json                 528/528  B 100.00%  48ms
Restored registry.mycompany.com/library/alpine:3.19.0 with 0 referrer(s)

✓ Pushed application/vnd.docker.image.rootfs.diff.tar.gzip                  9.56/9.56 MB 100.00%   14s
✓ Pushed application/vnd.docker.distribution.manifest.v2+json                 1.5/1.5 KB 100.00%  51ms
Restored registry.mycompany.com/library/nginx:1.25-alpine with 0 referrer(s)

Successfully restored 3 tag(s) from 3 repository(ies) to registry.mycompany.com in 28s.
```

A namespace can be added to the target, in which case repository paths are placed under it:

```bash
oras restore --input base-images.tar registry.mycompany.com/mirror
```

- `docker.io/library/busybox` → `registry.mycompany.com/mirror/library/busybox`

#### Mode 2: Selective Repository Restore

Restore only some of the artifacts in a backup. `--include` selects artifacts by their **source** reference, and the positional argument is the same `<target-registry>[/<namespace>]` as in Mode 1. Selection and destination are kept apart, so a selector is never mistaken for a destination.

```bash
oras restore --input base-images.tar \
  --include library/alpine \
  --include library/busybox \
  registry.mycompany.com
```

**Pattern syntax:** `[<registry>/]<repository>[:<tag>]`

- A pattern is split into a repository part and a tag part at the last `:` that comes after the last `/`. A `:` before the last `/` belongs to a registry port, so `registry.lan:5000/app` has no tag part and `registry.lan:5000/app:v1` has the tag part `v1`
- The repository part matches a stored `<registry>/<repository>` either in full or without its registry, so the registry is optional. A pattern without a `/` is always a repository, never a registry. Because both forms are tried, a pattern whose first component is a host also matches a repository path that starts with that host: `ghcr.io/*` selects every repository from `ghcr.io`, and also a repository such as `airgap.internal.company/ghcr.io/tool` that was restored earlier with `--preserve-source-registry`. Use `--dry-run` to check the selection
- The tag part matches the stored tag. Without a tag part, every tag of the matching repositories is selected
- `*` matches any sequence of characters, including `/`, within the part it appears in. Because the parts are split first, `*` never crosses from the repository into the tag: `library/alpine*` matches `library/alpine` and `library/alpine-edge`, with all their tags, and `library/alpine:3.*` matches tags of `library/alpine` starting with `3.`
- Patterns are compared literally against the stored references. Docker Hub short names are not expanded, so `alpine` does not match `docker.io/library/alpine`; use `library/alpine`. When a pattern matches nothing, the error lists stored repositories whose last path component equals the pattern's, e.g. "did you mean `library/alpine`?"

| Pattern | Selects |
|---|---|
| `library/alpine` | every tag of `library/alpine`, from any source registry |
| `docker.io/library/alpine` | every tag of `library/alpine` from `docker.io` only |
| `library/alpine:3.19.0` | one tag |
| `*:v1` | tag `v1` in every repository |
| `library/*` | every repository under `library/` |
| `library/alpine:3.*` | tags of `library/alpine` starting with `3.` |
| `registry.lan:5000/app` | every tag of `app` from `registry.lan:5000` |

**Behavior:**
- `--include` can be repeated; an artifact is restored if it matches any pattern
- A pattern that matches nothing fails before anything is pushed, so typos are not silently ignored
- Selected artifacts are mapped exactly as in Mode 1: repository paths are **preserved** under the target (e.g., `docker.io/library/alpine` → `registry.mycompany.com/library/alpine`), and `--preserve-source-registry` applies
- If a pattern selects the same path under more than one source registry (e.g., `docker.io/library/nginx` and `mirror.gcr.io/library/nginx`), the usual [collision check](#collisions) applies. Add the registry to the pattern, use `--preserve-source-registry`, or use a rules file (Mode 3)
- Tag-only entries from backups created by earlier versions have no recorded registry or repository. Only patterns whose repository part is exactly `*` match them, with the tag part applied as usual (e.g., `*:v1`, or `*` for every tag). A pattern that names a repository, such as `library/alpine:v1`, never matches a tag-only entry, so it cannot select tags from an unrelated repository; if it matches nothing else, it fails as an unmatched pattern
- `--include` cannot be combined with `--rules`, whose mappings select their own sources and tags
- An `--exclude` flag with the same syntax may be added later

**Output:**
```console
Loaded backup archive: base-images.tar (42.8 MB)
Found 3 repository(ies) in backup, restoring 2 repository(ies):
  ✓ docker.io/library/alpine → registry.mycompany.com/library/alpine
  ✓ docker.io/library/busybox → registry.mycompany.com/library/busybox
  - docker.io/library/nginx (skipped)

Restoring selected repositories...
✓ Restored registry.mycompany.com/library/alpine:3.19.0 with 0 referrer(s)
✓ Restored registry.mycompany.com/library/busybox:1.36.1 with 0 referrer(s)

Successfully restored 2 tag(s) from 2 repository(ies) in 12s.
Note: 1 repository(ies) in backup were not restored.
```

> [!TIP]
> To rename or restructure repositories during restore, use Mode 3 with a rules file.

#### Mode 3: Restore with Repository Mapping (Advanced)

For **advanced scenarios** requiring repository renaming or restructuring, use a rules file. This mode is mutually exclusive with positional repository arguments.

> [!IMPORTANT]
> The `--rules` flag cannot be used together with positional repository arguments. Use either:
> - A positional target for direct/selective restore (Mode 1 & 2)
> - Rules file for complex remapping scenarios (Mode 3)

**Rules File (`restore-rules.json`):**
```jsonc
{
  "mappings": [
    // Rename and relocate busybox
    {
      "source": "docker.io/library/busybox",
      "target": "registry.mycompany.com/base/busybox-custom"
    },
    // Change path structure for alpine
    {
      "source": "docker.io/library/alpine",
      "target": "registry.mycompany.com/images/alpine"
    },
    // Selective tags with mapping
    {
      "source": "docker.io/library/nginx",
      "target": "registry.mycompany.com/webservers/nginx",
      "tags": ["1.25-alpine"]
    }
  ]
}
```

**Command:**
```bash
oras restore --input base-images.tar --rules restore-rules.json
```

**Output:**
```console
Loaded backup archive: base-images.tar (42.8 MB)
Loaded rules configuration: restore-rules.json
Found 3 repository(ies) with 3 tag(s) in backup
Applying 3 mapping rule(s)

Restoring with mappings...
✓ docker.io/library/busybox → registry.mycompany.com/base/busybox-custom (1 tag)
✓ docker.io/library/alpine → registry.mycompany.com/images/alpine (1 tag)
✓ docker.io/library/nginx → registry.mycompany.com/webservers/nginx (1 tag)

Successfully restored 3 tag(s) from 3 repository(ies) with remapping in 22s.
```

### Restoring Backups from Multiple Registries

When a backup contains repositories from more than one registry, Mode 1 and Mode 2 drop each source registry host and keep the repository path:

```bash
oras restore --input app-deps.tar airgap.internal.company
```

- `docker.io/library/nginx` → `airgap.internal.company/library/nginx`
- `ghcr.io/oras-project/oras` → `airgap.internal.company/oras-project/oras`
- `registry.mycompany.com/apps/frontend` → `airgap.internal.company/apps/frontend`

Docker Hub repositories keep their `library/` prefix; restore does not apply Docker Hub's short-name normalization to target names.

#### Collisions

Dropping the source registry can map two source repositories to the same target, for example `docker.io/library/nginx` and `mirror.gcr.io/library/nginx`. Restore detects this before pushing anything and fails:

```console
Error: 2 source repositories map to the same target repository:
  docker.io/library/nginx     → airgap.internal.company/library/nginx
  mirror.gcr.io/library/nginx → airgap.internal.company/library/nginx

Recommendations:
  1. Use --preserve-source-registry to keep the source registry in the target path
  2. Use --rules to map each source repository to a distinct target
```

#### Keeping the Source Registry in the Target Path

`--preserve-source-registry` keeps the source registry host as the first path component of each target repository, which avoids collisions:

```bash
oras restore --input app-deps.tar --preserve-source-registry airgap.internal.company
```

- `docker.io/library/nginx` → `airgap.internal.company/docker.io/library/nginx`
- `ghcr.io/oras-project/oras` → `airgap.internal.company/ghcr.io/oras-project/oras`

The source host is turned into a valid repository path component:

- The host is lowercased, since host names are case-insensitive but repository names must be lowercase.
- A port separator `:` is replaced by `_`, e.g. `registry.lan:5000/app` → `airgap.internal.company/registry.lan_5000/app`. Host names cannot contain `_`, so this cannot collide with another host.
- An IPv6 literal host (e.g. `[::1]:5000`) cannot be encoded and fails before anything is pushed; use a rules file (Mode 3) for those repositories.

The target repository path, including any namespace and the encoded host but not the target registry, must not be longer than 255 characters; a longer name fails before anything is pushed. The same limit applies to targets in a rules file.

The flag applies to Mode 1 and Mode 2. It cannot be combined with `--rules`, where targets are given in full. It has no effect on tag-only entries from backups created by earlier versions, which record no source registry; they are restored to the target repository as without the flag.

### Selective Tag Restoration

Restore specific tags from specific repositories with `--include` (Mode 2):

```bash
oras restore --input base-images.tar \
  --include library/alpine:3.19.0 \
  --include library/busybox:1.36.1 \
  registry.mycompany.com
```

Restore one tag from every repository in the backup:

```bash
oras restore --input base-images.tar --include '*:v1' registry.mycompany.com
```

**Output:**
```console
Loaded backup archive: base-images.tar (42.8 MB)
Restoring selected tags from 2 repository(ies)

✓ Restored registry.mycompany.com/library/alpine:3.19.0 with 0 referrer(s)
✓ Restored registry.mycompany.com/library/busybox:1.36.1 with 0 referrer(s)

Successfully restored 2 tag(s) from 2 repository(ies) in 10s.
```

### Dry-Run Mode

Preview restore operations without making changes:

```bash
oras restore --input base-images.tar registry.mycompany.com --dry-run
```

**Output:**
```console
Loaded backup archive: base-images.tar (42.8 MB)
Found 3 repository(ies) with 3 tag(s)

[DRY RUN] The following operations would be performed:

Registry: registry.mycompany.com
  Repository: library/busybox (from docker.io/library/busybox)
    ✓ 1.36.1 (sha256:355b3a1...) + 0 referrer(s)
  
  Repository: library/alpine (from docker.io/library/alpine)
    ✓ 3.19.0 (sha256:51b6726...) + 0 referrer(s)
  
  Repository: library/nginx (from docker.io/library/nginx)
    ✓ 1.25-alpine (sha256:a5660da...) + 0 referrer(s)

[DRY RUN] Would restore 3 tag(s) from 3 repository(ies)
[DRY RUN] Total artifacts: 3 (including referrers)
[DRY RUN] Estimated upload size: 42.8 MB

No changes were made. Remove --dry-run to perform actual restore.
```

Dry-run also reports [collisions](#collisions), [tag conflicts](#rules-file-format) from rules files, invalid target names and unmatched `--include` patterns, so a mapping can be checked before any push. Dry-run runs every check that a real restore runs before pushing, and exits with an error if any of them fails.

## Inspecting Backup Contents

Backups are saved in standard OCI Image Layout format, allowing inspection using ORAS commands.

> [!NOTE]
> This proposal depends on [#1770](https://github.com/oras-project/oras/issues/1770) which adds `oras repo ls --oci-layout-path` support.

### List Repositories in Backup

```bash
oras repo ls --oci-layout-path base-images.tar
```

**Output:**
```console
docker.io/library/alpine
docker.io/library/busybox
docker.io/library/nginx
```

Or with a namespace filter:

```bash
oras repo ls --oci-layout-path base-images.tar docker.io/library
```

**Output:**
```console
alpine
busybox
nginx
```

### List Tags in a Repository

```bash
oras repo tags --oci-layout-path base-images.tar docker.io/library/busybox
```

**Output:**
```console
1.36.1
```

### Show Manifest Details

```bash
oras manifest fetch --oci-layout-path base-images.tar docker.io/library/busybox:1.36.1
```

### Discover Referrers

`base-images.tar` was created without `--include-referrers`, so it holds no referrers. Assume `localhost:5000/hello:v1` has an attached SBOM:

```bash
oras backup --output referrers.tar --include-referrers localhost:5000/hello:v1
oras discover --oci-layout-path referrers.tar localhost:5000/hello:v1
```

> [!WARNING]
> `oras discover` and `oras cp --include-referrers` read an OCI image layout by subject digest. They do not read the per-repository [referrer lists](#referrer-lists-referrers-tag-schema). When several repositories in a backup hold the same manifest, these commands show and copy the referrers of every one of those repositories. Only `oras restore` keeps referrers with their repository. Making these commands read the referrer lists is tracked in [#2623](https://github.com/oras-project/oras/issues/2623).

**Note:** All ORAS commands supporting `--oci-layout-path` can inspect backup contents with repository paths, with the referrer caveat above. Repositories from different registries are listed with their own registry host.

> [!IMPORTANT]
> Use `--oci-layout-path <path> <reference>` to address artifacts in a backup. The `--oci-layout <path>:<tag>` form splits on the last `:`, so it cannot address a full reference such as `docker.io/library/alpine:latest`, and `--oci-layout backup:latest` no longer resolves because no entry is stored under the bare tag.

## Dependencies

This proposal depended on the following, both now done:

- **[#1770](https://github.com/oras-project/oras/issues/1770)**: Support `oras repo ls --oci-layout-path` for listing repositories in OCI Image Layout backups.
- **[#2380](https://github.com/oras-project/oras/issues/2380)**: Remove the global registry flags from `oras backup` and `oras restore`, and provide the per-registry replacements listed in [Prerequisites](#prerequisites). Implemented in [#2693](https://github.com/oras-project/oras/pull/2693).

No oras-go change is needed for multi-registry backup. oras-go already resolves credentials per host (`auth.CredentialFunc` takes the `hostport`, and the credential store is keyed by host), so one command can talk to several registries, each with its own credentials. The single-registry limit came from the CLI applying one set of registry flags to every reference, which #2380 removes.

## Backup Format and Annotations

Backups are stored in standard OCI Image Layout format with full reference information preserved in annotations.

### Reference Annotation (`org.opencontainers.image.ref.name`)

The `org.opencontainers.image.ref.name` annotation in `index.json` always stores the full reference of the artifact, `<registry>/<repository>:<tag>` (e.g., `"docker.io/library/alpine:latest"`). This applies to single-repository, multi-repository and multi-registry backups alike. There is no tag-only mode and no flag to select one.

This approach:
- Aligns with the [OCI Image Spec](https://github.com/opencontainers/image-spec/blob/v1.1.1/annotations.md#pre-defined-annotation-keys), which allows both tag-only and full reference formats in `org.opencontainers.image.ref.name`
- Enables automation tools (e.g., air-gap packaging tools like [Zarf](https://github.com/zarf-dev/zarf)) to programmatically determine the original location of backed-up artifacts
- Addresses use cases described in [#1893](https://github.com/oras-project/oras/issues/1893)
- Disambiguates artifacts from different repositories and registries
- Keeps one backup format, so tools reading backups do not need to handle two layouts for new backups

The value is not limited in length by the OCI Image Spec. In practice it is bounded by the distribution-spec: tags are limited to 128 characters, and the spec notes that many clients limit the registry host plus `/` plus the repository name to 255 characters. Restore itself checks only that each target repository path is at most 255 characters.

> [!WARNING]
> Backups created by this version **cannot be restored** by earlier ORAS CLI versions, which treat the annotation value as a tag. Because `oras backup` and `oras restore` are experimental, this format change is made without an opt-in flag.

**Example `index.json` formats:**

**Single-repository backup:**
```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.index.v1+json",
  "manifests": [
    {
      "mediaType": "application/vnd.oci.image.index.v1+json",
      "digest": "sha256:4b7ce07002c69e8f3d704a9c5d6fd3053be500b7f1c69fc0d80990c2ad8dd412",
      "size": 9218,
      "annotations": {
        "org.opencontainers.image.ref.name": "docker.io/library/alpine:latest"
      }
    }
  ]
}
```

**Multi-registry backup:**

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.index.v1+json",
  "manifests": [
    {
      "mediaType": "application/vnd.oci.image.index.v1+json",
      "digest": "sha256:4b7ce07002c69e8f3d704a9c5d6fd3053be500b7f1c69fc0d80990c2ad8dd412",
      "size": 9218,
      "annotations": {
        "org.opencontainers.image.ref.name": "docker.io/library/alpine:latest"
      }
    },
    {
      "mediaType": "application/vnd.oci.image.index.v1+json",
      "digest": "sha256:355b3a1c6b8f2c7f0a1b5e8c3d9f1e2a4b6c8d0e2f4a6b8c0e2f4a6b8c0e2f4a",
      "size": 7892,
      "annotations": {
        "org.opencontainers.image.ref.name": "ghcr.io/oras-project/oras:v1.1.0"
      }
    }
  ]
}
```

#### Restore Behavior

`oras restore` parses each `org.opencontainers.image.ref.name` value with the ORAS reference parser:

- **Full reference** (all backups created by this version, e.g., `"docker.io/library/alpine:latest"`): The registry, repository and tag are extracted. The registry and repository identify the source for mapping; the tag is used as the destination tag.
- **Tag-only** (backups created by earlier versions, e.g., `"latest"`): Treated as a tag in a single repository with no recorded source. There is no repository path to keep, so the positional argument is the target repository, as today. Because a tag-only entry has no repository, the target must include one: `oras restore --input old-backup.tar target.com` fails before anything is pushed with an error asking for a target repository such as `target.com/myrepo`.

**Example:**
```bash
oras backup --output backup.tar docker.io/library/alpine:latest

# Restore to a different registry; the repository path is kept
oras restore --input backup.tar registry.mycompany.com
# Result: docker.io/library/alpine:latest → registry.mycompany.com/library/alpine:latest

# Restore under a namespace
oras restore --input backup.tar registry.mycompany.com/mirror
# Result: docker.io/library/alpine:latest → registry.mycompany.com/mirror/library/alpine:latest
```

> [!NOTE]
> The full reference format in `org.opencontainers.image.ref.name` conforms to the OCI spec's reference grammar: `component ("/" component)*` where each component matches `alphanum (separator alphanum)*` with character set `A-Za-z0-9` and separators `-._:@/+`.

### Referrer Lists (Referrers Tag Schema)

An OCI image layout has no notion of repositories, and tools find referrers in it by scanning manifests for a matching `subject` digest. When several repositories in one backup hold the same manifest, that scan cannot tell which repository each referrer came from. Without more information, a signature attached in one repository would be restored into every repository holding the manifest ([#2478](https://github.com/oras-project/oras/issues/2478)).

To keep referrers with their repository, the backup stores each repository's referrer lists in the format the [OCI Distribution Specification v1.1](https://github.com/opencontainers/distribution-spec/blob/v1.1.0/spec.md#referrers-tag-schema) defines for registries without the Referrers API, the **referrers tag schema**:

- A referrer list is an **image index** whose `manifests` are the descriptors of the subject's **direct** referrers, including each referrer's `artifactType` and annotations.
- The list is tagged `<alg>-<encoded digest>` of the subject (for example `sha256-5cf1b480…`, with the encoded digest truncated to 64 characters, as the specification requires) **in the repository it belongs to**. In a multi-repository backup, the tag goes into `org.opencontainers.image.ref.name` as a full reference, like every other entry: `<registry>/<repository>:<alg>-<encoded digest>`.
- Referrers of referrers are not flattened into the list. Each subject that has referrers gets its own list, as it would in a registry. For an image index, the manifests it lists get their own lists too.
- When a repeated backup replaces a list, the `org.oras.backup.referrers.replaced` annotation of the new one holds the digests of the referrers that earlier versions named and it does not, separated by commas. Those referrers stay in the layout, and `oras restore`, `oras discover` and `oras cp --include-referrers` do not warn about them. Once a referrer is deleted from the layout, the next list written for the subject no longer records it.

The size of a list does not affect `index.json`: each list is a separate blob, and `index.json` holds one tagged entry per repository and subject.

**Example:** `localhost:5000/hello:v1` and `localhost:5000/other/app:1.0` hold the same image. In `hello`, the image has an SBOM and a signature, and the SBOM has a signature of its own. `other/app` has no referrers, so it has no list.

```
index.json entries (org.opencontainers.image.ref.name -> content)
  localhost:5000/hello:v1                   -> sha256:5cf1b480…  image manifest
  localhost:5000/other/app:1.0              -> sha256:5cf1b480…  same image manifest
  localhost:5000/hello:sha256-5cf1b480…     -> image index [SBOM, signature]
  localhost:5000/hello:sha256-084ff461…     -> image index [signature on the SBOM]
  (no ref.name)                             -> the three referrer manifests
```

The list for `hello`'s image, stored as a blob:

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.index.v1+json",
  "manifests": [
    {
      "mediaType": "application/vnd.oci.image.manifest.v1+json",
      "digest": "sha256:084ff461…",
      "size": 812,
      "artifactType": "application/spdx+json"
    },
    {
      "mediaType": "application/vnd.oci.image.manifest.v1+json",
      "digest": "sha256:cf719c91…",
      "size": 726,
      "artifactType": "application/vnd.example.sig"
    }
  ]
}
```

#### Backup Behavior

With `--include-referrers`, for each tag, `oras backup`:

1. Copies the artifact and its referrers from the source repository, as today.
2. Writes, for the tag's manifest and for every subject in its referrer tree, an image index listing that subject's direct referrers **in the source repository**, and tags it `<registry>/<repository>:<alg>-<encoded digest>`.

A list is written only when the subject has referrers. Repeating a backup into the same directory replaces the list of a subject that no longer has referrers with an empty one. Two tags in the same repository that point to the same manifest share one list. The reported referrer count is taken from these lists:

```console
$ oras backup --output backup --include-referrers localhost:5000/hello:v1 localhost:5000/other/app:1.0
Pulled tag localhost:5000/hello:v1 with 1 referrer(s)
Pulled tag localhost:5000/other/app:1.0 with 0 referrer(s)
```

#### Restore Behavior

`oras restore` treats an entry as a referrer list, not as a tag, when its tag has the form `<alg>-<encoded digest>`, its content is an image index, and the digest is that of a manifest in the backup. Only tags whose encoded part is exactly 64 lowercase hex characters are considered, so ordinary tags such as `build-1234` are left alone. For `sha256` the tag is the whole digest. A longer digest, such as `sha512`, is stored truncated, so restore computes the referrers tag of the manifests reachable from the backup's tags and their referrers, and uses the first one that matches. Referrer lists are not counted or listed as tags, are not matched by `--include`, and are not pushed as tags.

For each tag it restores, only the referrers reachable through that repository's lists are restored and counted. A subject without a list in that repository has no referrers there. With `--exclude-referrers`, referrer lists are ignored and no referrers are restored.

When the target registry supports the Referrers API, the referrers are pushed and the registry builds its own lists. Otherwise, ORAS maintains the `<alg>-<encoded digest>` tags in the target repository, as for any push of a referrer.

> [!NOTE]
> A repository backed up without `--include-referrers` from a registry that lacks the Referrers API may already contain `<alg>-<encoded digest>` tags created by clients. Backup stores them like any other tag, and restore reads them as that repository's referrer lists. This matches the state of the source repository. A list copied this way does not record replaced referrers.

> [!IMPORTANT]
> `oras backup` and `oras restore` are experimental, and this format is not compatible with backups made by earlier versions of ORAS, which contain no referrer lists. Restoring such a backup restores no referrers. When a backup contains referrers of a tag's manifest but the tag's repository has no list for it, `oras restore` warns that the referrers are skipped and recommends creating the backup again with the current version.

#### Why Not a Custom Annotation?

An earlier draft recorded each tag's referrers as a comma-separated list of digests in an `org.oras.backup.referrers` annotation on its `index.json` entry. The referrers tag schema is preferred because:

- **It is standard:** other tools that implement the distribution specification can read the lists, and ORAS does not have to define and maintain a new format.
- **It scales:** an annotation grows with every referrer, is repeated for every tag that shares the manifest, and is rewritten with all of `index.json` on every tag change. A list is a separate blob.
- **It matches registries:** lists are per repository and per subject and contain direct referrers only.

## Rules File Format

The rules file uses JSON format for defining complex restore scenarios:

```jsonc
{
  // Global settings (optional)
  "settings": {
    "exclude-referrers": false,  // Exclude referrers during restore
    "fail-fast": true            // Only true, the default, is supported
  },
  "mappings": [
    // Example 1: Simple repository rename
    {
      "source": "registry-a.mycompany.com/old/name",
      "target": "registry-b.mycompany.com/new/name"
    },
    // Example 2: Selective tag restore
    {
      "source": "registry-a.mycompany.com/app",
      "target": "registry-b.mycompany.com/app",
      "tags": ["v1.0", "v1.1", "latest"]
    },
    // Example 3: Exclude referrers for specific repo
    {
      "source": "registry-a.com/untrusted",
      "target": "registry-b.com/untrusted",
      "exclude-referrers": true
    },
    // Example 4: Repository consolidation
    {
      "source": "registry-a.com/microservices/service-1",
      "target": "registry-b.com/unified/services"
    },
    {
      "source": "registry-a.com/microservices/service-2",
      "target": "registry-b.com/unified/services"
    },
    {
      "source": "registry-a.com/microservices/service-3",
      "target": "registry-b.com/unified/services"
    },
    // Example 5: Tag renaming during restore
    {
      "source": "registry-a.com/app",
      "target": "registry-b.com/app",
      "tag-mappings": {
        "latest": "stable",
        "v2.0-rc1": "v2.0"
      }
    }
  ]
}
```

Each `source` is a full repository reference including its registry, so rules can tell apart repositories with the same path on different registries. Each source may be mapped only once, and a source or a listed tag that is not in the backup fails before anything is pushed. Repositories in the backup that no rule maps are not restored and are reported as skipped. When `tags` is given, every key of `tag-mappings` must be in it. Rules cannot be used with backups created by earlier versions, which record only tags. Unknown and repeated keys in the file are rejected.

`"fail-fast": false`, which would continue after a failed tag and report the failures at the end, is not supported yet.

When several sources map to the same target repository (as in Example 4), their tags must not overlap. If two sources would write the same tag to the same target, restore fails before pushing anything and names the conflicting tag.

## User Experience Enhancements

### Progress Reporting

For multi-repository operations, progress is organized by repository. Each repository is shown with its full name, including the registry, so multi-registry backups read the same way:

```console
Backing up 3 repositories...

[1/3] docker.io/library/busybox
  ✓ 1.36.1 (3/3 artifacts, 4.2 MB)
  Repository complete: 3 artifacts, 4.2 MB

[2/3] docker.io/library/alpine
  ✓ 3.19.0 (3/3 artifacts, 7.8 MB)
  Repository complete: 3 artifacts, 7.8 MB

[3/3] docker.io/library/nginx
  ✓ 1.25-alpine (4/4 artifacts, 30.8 MB)
  Repository complete: 4 artifacts, 30.8 MB

Exported to base-images.tar (42.8 MB)
Successfully backed up 3 repositories with 3 tags in 52s
```

### Error Handling

Both commands stop at the first failure; continuing past a failure is not supported yet (see [Rules File Format](#rules-file-format) for `fail-fast`).

- **Backup** resolves the tags of every repository before copying anything, so an unknown repository or tag, or a registry that rejects the credentials, fails before any artifact is copied. A failure while copying stops the backup. A tar archive is only written once every tag is backed up, and an output file the command created is removed. A directory output keeps what was copied before the failure.
- **Restore** checks the whole mapping before pushing anything (see [Validation and Safety](#validation-and-safety)). Tags are pushed in order, and a failure stops the restore with a summary of how many tags were restored to each target registry before it.

## Validation and Safety

### Command Validation

The restore command validates arguments to prevent conflicting options:

```bash
# ERROR: Cannot use --rules with positional repository args
oras restore --input backup.tar --rules rules.json registry.io/repo
```

**Output:**
```console
Error: --rules cannot be used with positional repository arguments.

Use either:
  - A target registry, optionally with --include, for direct/selective restore:
      oras restore --input backup.tar --include library/alpine registry.io
  
  - Rules file for repository mapping:
      oras restore --input backup.tar --rules rules.json
```

Other validation errors, all raised before any artifact is copied:

- **Removed registry flags**: any of the flags listed in [Removed Flags](#removed-flags), with an error that points to the per-registry configuration
- **Target collisions**: two source repositories map to the same target repository (see [Collisions](#collisions))
- **Invalid target names**: a target repository that is not a valid repository name, or whose path, without the target registry, is longer than 255 characters. This covers an IPv6 source host with `--preserve-source-registry`, which cannot be encoded (see [Keeping the Source Registry in the Target Path](#keeping-the-source-registry-in-the-target-path))
- **Tag conflicts**: two sources write the same tag to the same target repository
- **Tag or digest in the restore target**: the positional argument must be `<target-registry>[/<namespace>]`; use `--include` to select tags
- **Unmatched patterns**: an `--include` pattern that matches nothing in the backup
- **Missing target repository**: a backup created by an earlier version (tag-only `ref.name`) restored to a bare registry such as `target.com`
- **Conflicting options**: `--preserve-source-registry` or `--include` used together with `--rules`

## Authentication Handling

`oras backup` and `oras restore` can talk to more than one registry in a single command: a backup can read from several source registries, and a restore with a rules file can push to several target registries. A flag that holds one value for "the registry" is ambiguous in that case. It is unclear which registry `--plain-http` or `--ca-file` is meant for, and credentials, client certificates and headers would be sent to every registry the command talks to.

To keep the behavior the same whether a command touches one registry or many, both commands drop the global registry flags and take all registry settings from per-registry configuration. This applies even when all references share one registry.

### Removed Flags

| Removed flag(s) | Replacement |
|---|---|
| `-u`/`--username`, `-p`/`--password`, `--password-stdin`, `--identity-token`, `--identity-token-stdin` | `oras login` for each registry (credential store), or `--registry-config` |
| `--ca-file`, `--cert-file`, `--key-file` | Per-registry CA and client certificates in `certs.d` |
| `--insecure` | `insecure = true` for the registry in `registries.conf` |
| `--plain-http` | `insecure = true` for the registry in `registries.conf`, which tries HTTPS without verification first and falls back to plain HTTP, as podman does; `localhost` keeps its plain HTTP auto-detection |
| `--distribution-spec` | Referrers API auto-detection per registry, or `referrers-api` for the registry in `registries.conf` |
| `-H`/`--header` | None. Per-registry headers are out of scope |

### Kept Flags

| Flag | Why it stays |
|---|---|
| `--registry-config` | The auth file is keyed by registry host |
| `--resolve` | Each entry names its own `host:port` |
| `--tls-key-exchanges` | It sets the TLS key exchanges offered to every registry and carries no registry-specific value |

A removed flag is still accepted by the parser, but hidden, so that using it fails with an error that points to the per-registry configuration instead of an unknown-flag error.

### Prerequisites

Both prerequisites for removing the flags are implemented:

- **Per-registry plain HTTP.** A host marked `insecure = true` in `registries.conf` tries unverified HTTPS first and falls back to plain HTTP, as podman does. `--insecure` on other commands does the same: it tries unverified HTTPS first, falls back to plain HTTP with a warning, and refuses to send credentials or `--header` values over the downgraded connection unless `--plain-http` is given. Credentials are stored and looked up under the registry as written in the reference, with or without its port, so `registry.example` and `registry.example:5000` are separate entries.
- **Containers configuration.** `oras backup` and `oras restore` read `registries.conf`, `certs.d` and the containers `auth.json` without `ORAS_EXPERIMENTAL_CONTAINERS_CONFIG`. Other commands still need the variable.

**Example:**
```bash
# Store credentials for each source registry
oras login ghcr.io
oras login registry.mycompany.com

# Backup from Docker Hub, GHCR and a private registry in one operation
oras backup --output app-deps.tar \
  docker.io/library/nginx:1.25-alpine \
  ghcr.io/myorg/private-tool:v1.0 \
  registry.mycompany.com/app/frontend:v2.0
```

## Advanced Use Cases

### Use Case 1: Registry Migration

Migrate specific repositories between registries:

```bash
# Step 1: Backup from Docker Hub
oras backup --output migration.tar \
  docker.io/library/busybox:1.36.1 \
  docker.io/library/alpine:3.19.0

# Step 2: Restore to private registry, under the base-images namespace
oras restore --input migration.tar \
  registry.mycompany.com/base-images
# docker.io/library/busybox:1.36.1 → registry.mycompany.com/base-images/library/busybox:1.36.1
# docker.io/library/alpine:3.19.0  → registry.mycompany.com/base-images/library/alpine:3.19.0
```

### Use Case 2: Multi-Environment Promotion

Promote tested artifacts from staging to production:

```bash
# Backup specific versions from staging
oras backup --output staging-promotion.tar \
  staging.mycompany.com/apps/frontend:v2.0 \
  staging.mycompany.com/apps/backend:v2.0 \
  staging.mycompany.com/apps/cache:v2.0

# Restore to production with renaming
oras restore --input staging-promotion.tar --rules promotion-rules.json
```

**promotion-rules.json:**
```jsonc
{
  "mappings": [
    {
      "source": "staging.mycompany.com/apps/frontend",
      "target": "production.mycompany.com/apps/frontend",
      "tag-mappings": {
        "v2.0": "latest"
      }
    },
    {
      "source": "staging.mycompany.com/apps/backend",
      "target": "production.mycompany.com/apps/backend",
      "tag-mappings": {
        "v2.0": "latest"
      }
    },
    {
      "source": "staging.mycompany.com/apps/cache",
      "target": "production.mycompany.com/apps/cache",
      "tag-mappings": {
        "v2.0": "stable"
      }
    }
  ]
}
```

### Use Case 3: Disaster Recovery

Create comprehensive backups, including attached signatures and SBOMs, with scheduled automation:

```bash
# Daily backup script for critical repositories
DATE=$(date +%Y%m%d)
oras backup --output /backups/critical-apps-$DATE.tar \
  --include-referrers \
  registry.mycompany.com/production/frontend \
  registry.mycompany.com/production/backend \
  registry.mycompany.com/production/database

# Retention: Keep last 7 days
find /backups -name "critical-apps-*.tar" -mtime +7 -delete

# After incident, restore specific version
# Target the registry: repository paths such as production/frontend are kept
oras restore --input /backups/critical-apps-20251120.tar \
  registry.mycompany.com \
  --dry-run  # Verify first

# Then actual restore
oras restore --input /backups/critical-apps-20251120.tar \
  registry.mycompany.com

# Or restore only the frontend
oras restore --input /backups/critical-apps-20251120.tar \
  --include production/frontend \
  registry.mycompany.com
```

### Use Case 4: Repository Consolidation

Consolidate multiple legacy repositories:

```bash
# Backup scattered repositories
oras backup --output legacy-apps.tar \
  legacy-registry.mycompany.com/team-a/app-1 \
  legacy-registry.mycompany.com/team-b/app-2 \
  legacy-registry.mycompany.com/team-c/app-3 \
  legacy-registry.mycompany.com/shared/utils

# Restore to unified structure
oras restore --input legacy-apps.tar --rules consolidation-rules.json
```

**consolidation-rules.json:**
```jsonc
{
  "mappings": [
    {
      "source": "legacy-registry.mycompany.com/team-a/app-1",
      "target": "registry.mycompany.com/services/app-1"
    },
    {
      "source": "legacy-registry.mycompany.com/team-b/app-2",
      "target": "registry.mycompany.com/services/app-2"
    },
    {
      "source": "legacy-registry.mycompany.com/team-c/app-3",
      "target": "registry.mycompany.com/services/app-3"
    },
    {
      "source": "legacy-registry.mycompany.com/shared/utils",
      "target": "registry.mycompany.com/libs/common"
    }
  ]
}
```

### Use Case 5: Air-Gapped Deployment

Transfer application stack to air-gapped environment:

```bash
# On connected system: Backup from company registry
oras backup --output application-stack.tar \
  registry.mycompany.com/apps/frontend:v2.0 \
  registry.mycompany.com/apps/backend:v2.0 \
  registry.mycompany.com/apps/database:v2.0

# Transfer application-stack.tar via secure channel

# On air-gapped system: Restore to internal registry, under the production namespace
oras restore --input application-stack.tar \
  airgap.internal.company/production
# registry.mycompany.com/apps/frontend:v2.0 → airgap.internal.company/production/apps/frontend:v2.0
# registry.mycompany.com/apps/backend:v2.0  → airgap.internal.company/production/apps/backend:v2.0
# registry.mycompany.com/apps/database:v2.0 → airgap.internal.company/production/apps/database:v2.0
```

**For dependencies from multiple registries:**

Back up everything into one archive, then restore it to a single internal registry:

```bash
# On connected system: one backup from Docker Hub, GHCR and the company registry
oras backup --output application-stack.tar \
  --include-referrers \
  docker.io/library/nginx:1.25-alpine \
  docker.io/library/redis:7.2-alpine \
  ghcr.io/oras-project/oras:v1.1.0 \
  registry.mycompany.com/apps/frontend:v2.0

# On air-gapped system: restore all repositories, keeping the source registry in the path
oras restore --input application-stack.tar \
  --preserve-source-registry \
  airgap.internal.company
# docker.io/library/nginx              → airgap.internal.company/docker.io/library/nginx
# ghcr.io/oras-project/oras            → airgap.internal.company/ghcr.io/oras-project/oras
# registry.mycompany.com/apps/frontend → airgap.internal.company/registry.mycompany.com/apps/frontend
```

Tools that package images for air-gapped environments can read the full reference of each artifact from `index.json` to find where it came from.

## Flag Reference

### Backup Flags (New)

- `--dry-run`: Preview backup operation without downloading artifacts

### Restore Flags (New)

- `--rules <file>`: Rules configuration file for repository mapping
- `--include <pattern>`: Restore only the artifacts whose source reference matches `[<registry>/]<repository>[:<tag>]`, with `*` as a wildcard (Mode 2). Repeatable. Cannot be used with `--rules`.
- `--preserve-source-registry`: Keep the source registry host as the first path component of each target repository (Modes 1 and 2). Avoids collisions when restoring a multi-registry backup to one registry. Cannot be used with `--rules`.

### Common Flags (Removed)

The global credential, TLS, header and distribution-spec flags are removed from both commands. `--registry-config`, `--resolve` and `--tls-key-exchanges` remain. See [Removed Flags](#removed-flags) for the replacement of each flag.

## Backward Compatibility

Existing single-repository backup command lines continue to work, unless they use one of the [removed registry flags](#removed-flags):

```bash
oras backup --output backup.tar registry.com/repo:tag
oras backup --output backup.tar registry.com/repo
```

**Restore target:** `oras restore` always treats a single positional argument as `<target-registry>[/<namespace>]` and keeps the source repository path under it. This changes existing restore command lines:

```bash
oras backup --output backup.tar registry.com/team/repo:tag
oras restore --input backup.tar target.com/team/repo
# Before: registry.com/team/repo:tag → target.com/team/repo:tag
# Now:    registry.com/team/repo:tag → target.com/team/repo/team/repo:tag

oras restore --input backup.tar target.com
# Now:    registry.com/team/repo:tag → target.com/team/repo:tag
```

Tag-only backups created by earlier versions are the exception: they record no repository path, so the argument remains the target repository.

**Tag selection:** the target argument no longer accepts tags. Today `oras restore --input backup.tar target.com/repo:v1,v2` restores only `v1` and `v2`; it is now rejected with an error instead of being reinterpreted, so existing scripts fail visibly rather than restoring everything. Use `--include` instead:

```bash
# Before: a backup of registry.com/repo, restoring v1 and v2 to target.com/repo
oras restore --input backup.tar target.com/repo:v1,v2
# Now: the repository path repo is kept, so the target is the registry
oras restore --input backup.tar --include '*:v1' --include '*:v2' target.com
```

For a tag-only backup created by an earlier version, which records no repository path, the target is still the repository: `oras restore --input old-backup.tar --include '*:v1' --include '*:v2' target.com/repo`.

**Backup format:** `oras backup` and `oras restore` are experimental, and this proposal changes the backup format without an opt-in flag:

- **New backups, new client**: Supported.
- **Old (tag-only) backups, new client**: Supported. Restore treats a tag-only `ref.name` as a tag and requires an explicit target repository, as today; a bare registry target is rejected. Tags are selected with `--include` (e.g., `--include '*:v1'`) rather than a `:tag` suffix on the target.
- **New backups, old client**: Not supported. Earlier versions use the `ref.name` value directly as the destination tag, which fails for a full reference. Users must upgrade the client that restores.
- **Other ORAS commands on new backups**: Address artifacts with `--oci-layout-path <path> <full-reference>`; `--oci-layout <path>:<tag>` no longer resolves (see [Inspecting Backup Contents](#inspecting-backup-contents)).

**Registry flags:** command lines that use any of the [removed flags](#removed-flags) fail with an error that names the replacement:

```bash
# Before
oras backup --output backup.tar -u user -p secret --plain-http registry.lan:5000/app:v1
# Now
oras login registry.lan:5000
oras backup --output backup.tar registry.lan:5000/app:v1   # plain HTTP configured for registry.lan:5000
```

The release notes for the version that ships this change must call out the format change, the new interpretation of the restore target and the removed flags.

## Summary

This proposal extends `oras backup` and `oras restore` with multi-repository support across one or more registries. The design focuses on intentional, bounded backup operations where users explicitly specify which repositories to include.

Key features:
- **Multiple repositories in single backup**: Backup from multiple explicitly-specified repos, in one registry or several
- **Full references**: Every backup records `<registry>/<repository>:<tag>` for each artifact
- **Flexible restore options**: Direct, selective, or rules-based restoration
- **Repository mapping**: Powerful remapping capabilities for restructuring during restore, with collision detection
- **Safety features**: Dry-run preview and clear validation
- **Enterprise-ready**: Credentials and connection settings per registry, error recovery, and progress reporting
- **Consistent restore targets**: Repository paths are always kept under the restore target; existing backup command lines work unless they use a removed registry flag, and existing backups remain restorable

**Out of Scope:**
- **Entire registry backup**: Not supported. Use registry-native replication/backup features for registry-wide operations.
- **Pattern-based backup selection**: Backup takes explicit references only; wildcards over registry contents are not included in this proposal and may be considered in future iterations if customer demand exists. (Restore's `--include` patterns only match what is already in the backup.)
- **Per-registry flag syntax**: Flags such as `--header <host>=<name>:<value>` are not included. Registry settings come from configuration files; per-registry flags may be considered later if there is demand.

