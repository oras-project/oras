# Proposal: Pull Referrers with `oras pull`

## Overview

This proposal adds an `--include-referrers` flag to `oras pull` that downloads the referrers of an artifact (signatures, SBOMs, vulnerability reports, attestations) as files, along with a `--referrers-only` flag that skips the subject's own files. Each referrer is written into its own directory, named by its digest, so files from different referrers never collide.

Tracking issue: [#1308](https://github.com/oras-project/oras/issues/1308). It also covers [#834](https://github.com/oras-project/oras/issues/834), which was closed as a duplicate.

## Problem Statement & Motivation

In secure supply chain workflows, users want the metadata attached to an image before, or instead of, the image itself. Examples:

- Read the SBOM of a large image to decide whether to use it.
- Feed a vulnerability report or an attestation into a policy engine.
- Collect all supply chain metadata of a release into a directory for an audit.

Today this takes one `oras discover` and one `oras pull <name>@<digest>` per referrer, plus a script to keep the results apart. `oras pull --platform` on a multi-arch image does not help, because it pulls the image and ignores its referrers ([#834](https://github.com/oras-project/oras/issues/834)).

The hard part is not fetching referrers. It is where to put the files. `oras pull` writes every layer to the output directory under the name in its `org.opencontainers.image.title` annotation. Referrers of one subject often share names: an SPDX SBOM and a CycloneDX SBOM can both be `sbom.json`, and signatures from several signers can all be `signature.sig`. Writing them into one directory overwrites files or, with `--keep-old-files`, fails.

### Goals

- Pull the referrers of an artifact as files, with or without the artifact itself.
- Never let two referrers write to the same path.
- Give scripts stable paths and enough metadata to find a referrer by artifact type.
- Keep the current behavior of `oras pull` unchanged when the new flags are not used.

### Non-Goals

- Verifying signatures or attestations. That is the job of tools such as [Notation](https://notaryproject.dev/) and [cosign](https://github.com/sigstore/cosign). Pulling a referrer does not make it trustworthy.
- Letting users name individual pulled files. That is [#1159](https://github.com/oras-project/oras/issues/1159), and this proposal does not depend on it.
- Defining a new OCI format. The layout below is ORAS behavior, not an OCI specification.

## Background & Context

A referrer is a manifest whose `subject` field points at another manifest. Registries list the referrers of a manifest through the [Referrers API](https://github.com/opencontainers/distribution-spec/blob/v1.1.1/spec.md#listing-referrers), or through the [referrers tag schema](https://github.com/opencontainers/distribution-spec/blob/v1.1.1/spec.md#unavailable-referrers-api) when the API is unavailable.

ORAS already works with referrers in other commands:

- `oras discover` lists them and filters them with `--artifact-type`.
- `oras cp --include-referrers` copies an artifact together with its referrers, recursively.
- `oras cp --referrers-only` copies the referrers without the artifact, and filters them with `--artifact-type`.
- `oras pull --include-subject` follows the link in the other direction, from an artifact to its subject.

## Scenarios

1. **Inspect an SBOM before pulling an image.** A user pulls only the SPDX SBOMs of `registry.example/app:v1` without downloading the image layers, reviews them, and then decides whether to pull the image.
2. **Pull referrers of one platform.** A user pulls the referrers attached to the `linux/amd64` manifest of a multi-arch image, without knowing their digests ([#834](https://github.com/oras-project/oras/issues/834)).
3. **Collect release evidence.** A CI job pulls an artifact together with all of its signatures, SBOMs and attestations into one directory and archives it.

## Existing Solutions or Expectations

- **`oras discover` plus `oras pull <digest>`**: works, but takes one command per referrer and leaves layout and collisions to the user.
- **`oras cp --to-oci-layout` with `--include-referrers` or `--referrers-only`**: copies the referrers, with or without the subject, into an OCI image layout. The result is content-addressed blobs, not named files, so a user still has to read the manifests to find an SBOM. It is the right tool when the consumer reads OCI layouts, for example `notation verify --oci-layout`, and remains so after this proposal.

## Proposal

### User Experience

```bash
# Pull an artifact and its referrers
oras pull --include-referrers localhost:5000/app:v1

# Pull only the referrers, not the artifact's own files
oras pull --referrers-only localhost:5000/app:v1

# Pull only the SPDX SBOMs of an artifact
oras pull --referrers-only --artifact-type application/spdx+json localhost:5000/app:v1

# Pull the referrers of one platform of a multi-arch image
oras pull --referrers-only --platform linux/amd64 localhost:5000/app:v1
```

New flags:

| Flag | Description |
|---|---|
| `--include-referrers` | [Preview] Pull the artifact's files and the files of its referrers. Same name and meaning as in `oras cp`. |
| `--referrers-only` | [Preview] Pull the files of the referrers only. The artifact's manifest is resolved, but its layers are not downloaded. Cannot be combined with `--include-referrers`, as in `oras cp`. |
| `--artifact-type <type>` | [Preview] Pull only referrers of this artifact type. Requires `--include-referrers` or `--referrers-only`. Same meaning as in `oras discover`. |

`oras cp` accepts `--artifact-type` only with `--referrers-only`. `oras pull` also accepts it with `--include-referrers`, so that a user can pull an artifact together with, for example, only its SBOMs in one command.

The new flags are marked `[Preview]` in the first release, as `--include-referrers` and `--referrers-only` are in `oras cp`.

`--platform` resolves the reference to a platform-specific manifest first, then pulls the referrers of that manifest. This is the same rule `oras discover --platform` uses.

Without `--platform`, when the reference is an image index, referrers are found as `oras cp --include-referrers` finds them: those of the index and those of every manifest the index lists, recursively. SBOMs attached to each platform manifest are therefore pulled too. The `subject` of each entry in the [formatted output](#formatted-output) is the full descriptor from the index, including its `platform`, so a script can tell which platform a referrer belongs to without another lookup.

If no referrer matches, the pull succeeds. The `referrers` list in the formatted output is empty, and the text output says that no referrers were found. With `--referrers-only`, nothing is written to the output directory.

### Output Layout

The subject's files are written to the output directory as today. Each referrer is written into its own directory under `referrers/`, named after the referrer's manifest digest:

```
out/
├── app.tar.gz                      # subject files, as today (absent with --referrers-only)
└── referrers/
    ├── sha256-3f9a…/               # SPDX SBOM
    │   └── sbom.json
    ├── sha256-81c2…/               # CycloneDX SBOM, also named sbom.json
    │   └── sbom.json
    ├── sha256-a07e…/               # signature of the SPDX SBOM (a referrer of a referrer)
    │   └── signature.sig
    └── sha256-c5d4…/               # signature whose layer has no title
        └── sha256-e19b…
```

Rules:

- **Directory name.** The digest is written as `<algorithm>-<encoded>`, for example `sha256-3f9a…`. This is the same digest-to-name conversion as the [referrers tag schema](https://github.com/opencontainers/distribution-spec/blob/v1.1.1/spec.md#unavailable-referrers-api), without the 64-character truncation, which only exists because of the tag length limit. A `:` is not used because it is not allowed in Windows file names.
- **Referrers of referrers.** Referrers are pulled recursively, as `oras cp --include-referrers` copies them. They are placed flat under `referrers/`, not nested under their subject, so paths stay short on Windows. The parent of each referrer is reported in the formatted output.
- **`--artifact-type`.** The filter applies to every level, as in `oras cp`. A referrer of a filtered-out referrer is not pulled. So the layout above cannot be produced with a filter: `--artifact-type application/spdx+json` pulls the SPDX SBOM `sha256-3f9a…` but not its signature `sha256-a07e…`, whose type differs. To pull SBOMs together with their signatures, pull without `--artifact-type` and select from the formatted output.
- **Named layers of a referrer** follow the existing `oras pull` rules: they are named by `org.opencontainers.image.title`, and directories pushed with `oras push` are unpacked.
- **Unnamed layers of a referrer** are written as `<algorithm>-<encoded>`, the layer's own digest in the same form as the directory name. Signatures and attestations are often pushed without a title, so skipping these layers, as `oras pull` does for the subject, could leave nothing on disk. The empty descriptor (`application/vnd.oci.empty.v1+json`) and unnamed configs are still skipped. Unnamed layers of the subject are skipped as today.
- **Index referrers.** A referrer that is an image index gets its own directory, and each manifest it lists is pulled into a subdirectory named after that manifest's digest: `referrers/<index digest>/<manifest digest>/`. Pulling every manifest into one directory, as `oras pull` does today for an index, would fail with `duplicate name` when two manifests carry a file with the same name, for example a per-platform SBOM index whose entries are all `sbom.json`.

### Why the Digest

Several layouts were considered:

| Option | Problem |
|---|---|
| All files in the output directory, fail on collision | Fails in the most common case, several SBOMs or signatures with the same name |
| Add a suffix on collision (`sbom-1.json`) | The suffix depends on the order the registry lists referrers, so paths are not stable |
| One directory per artifact type | Two referrers of the same type still collide |
| User-provided names ([#1159](https://github.com/oras-project/oras/issues/1159)) | Does not scale to an unknown number of referrers |
| Nested directories that follow the referrer graph | Deep paths that exceed Windows path limits |
| **One flat directory per referrer digest** | Directory names are opaque; addressed by the formatted output below |

A digest is unique, stable across pulls, needs no user input, and is how ORAS already identifies referrers in `oras discover` and `oras pull <name>@<digest>`.

### Formatted Output

Because directory names are digests, scripts find referrers through `--format json` or `--format go-template`, not by path. The formatted output, not a listing of `referrers/`, is the source of truth for the referrers of the current pull (see [Compatibility](#compatibility)). The pull output gains a `referrers` list. Each entry has the referrer's descriptor, its subject's descriptor, and the files written for it. File entries are shortened below; they keep every field of the current `oras pull` output.

```json
{
  "reference": "localhost:5000/app@sha256:9d1c…",
  "files": [
    { "path": "/work/out/app.tar.gz", "mediaType": "application/vnd.oci.image.layer.v1.tar", "digest": "sha256:…", "size": 1024, "annotations": { "org.opencontainers.image.title": "app.tar.gz" } }
  ],
  "referrers": [
    {
      "reference": "localhost:5000/app@sha256:3f9a…",
      "mediaType": "application/vnd.oci.image.manifest.v1+json",
      "artifactType": "application/spdx+json",
      "digest": "sha256:3f9a…",
      "size": 712,
      "subject": { "mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": "sha256:9d1c…", "size": 1180 },
      "files": [
        { "path": "/work/out/referrers/sha256-3f9a…/sbom.json", "mediaType": "application/spdx+json", "digest": "sha256:…", "size": 2048, "annotations": { "org.opencontainers.image.title": "sbom.json" } }
      ]
    }
  ]
}
```

For example, to list the paths of every SPDX SBOM:

```bash
oras pull --referrers-only --format json localhost:5000/app:v1 \
  | jq -r '.referrers[] | select(.artifactType == "application/spdx+json") | .files[].path'
```

The list is flat, matching the flat directory layout, rather than nested as in `oras discover --format json`, where each descriptor carries its own `referrers` list. A flat list lets `jq` select referrers at any level with one filter, as above, instead of a recursive walk; the graph is still available through each entry's `subject`. A script that already walks `discover` output can rebuild the tree by grouping on `subject.digest`. `subject` is a full descriptor, as in `discover`, rather than a bare digest, so that it does not have to change shape later.

Referrers skipped for their content (see [Security](#security)) are listed in a `skippedReferrers` field, each with its descriptor, its subject's descriptor and an `error` message, so that an audit script can detect an incomplete result without parsing stderr:

```json
"skippedReferrers": [
  {
    "mediaType": "application/vnd.oci.image.manifest.v1+json",
    "artifactType": "application/vnd.cncf.notary.signature",
    "digest": "sha256:c5d4…",
    "size": 640,
    "subject": { "mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": "sha256:9d1c…", "size": 1180 },
    "error": "path traversal disallowed: ../../app.tar.gz"
  }
]
```

The `referrers` and `skippedReferrers` fields are added only when `--include-referrers` or `--referrers-only` is used, so the existing output does not change. With `--referrers-only`, `files` is empty.

The text output prints one line per referrer with its digest, artifact type and directory, followed by its files.

### Security

Anyone who can push to a repository can attach referrers to any manifest in it. Referrer content is therefore less trusted than the subject:

- Each referrer's files are written by a file store rooted at that referrer's own directory. Path traversal is checked against that directory, so a title such as `../../app.tar.gz` cannot reach the subject's files or another referrer's files. `--allow-path-traversal` does not lift this restriction for referrers.
- A referrer that fails this check, or any other check on its content, is skipped rather than failing the pull. The files the current pull created for it are removed, a warning naming its digest is printed to stderr, and it is left out of the `referrers` list, as are its own referrers. It is listed in `skippedReferrers` instead (see [Formatted Output](#formatted-output)). Failing the whole pull would let anyone who can push a referrer break `--include-referrers` for everyone pulling from that repository. Errors not caused by referrer content, such as network or registry errors, still fail the pull.
- A file that already exists on disk is not a failed check on referrer content. With `--keep-old-files`, an existing file at a referrer's path fails the pull, as it does for the subject's files today, and nothing that existed before the pull is removed.
- `--max-unpack-size` applies to each unpacked layer of every referrer.
- No limit is placed on the number of referrers or their total size, as in `oras cp --include-referrers`. `--artifact-type` narrows what is pulled; a `--depth` option is listed under [Future Work](#future-work).
- If a subject file's title would place it at or under `referrers` (a file titled `referrers`, a pushed directory named `referrers`, or a title such as `referrers/x`), the pull fails instead of mixing it with referrer content.
- On failure, partial output is removed, as `oras pull` does today.
- The documentation states that pulling a referrer does not verify it, and points to Notation and cosign for verification.

### Compatibility

- Without the new flags, `oras pull` behaves exactly as today.
- On a registry without the Referrers API, referrers are found through the referrers tag schema, as in `oras discover` and `oras cp`. `oras pull` gains the `--distribution-spec` flag that `oras discover` has, to select the method.
- `--include-subject` and `--include-referrers` can be combined. The subject of the pulled artifact is pulled as today, and referrers are pulled for the artifact named in the reference only. `--include-subject` cannot be combined with `--referrers-only`, since no files of the artifact, and so none of its subject, are pulled.
- `--config-output` (and the deprecated `--config`) only ever writes the config of the artifact named in the reference, never the config of a referrer. It cannot be combined with `--referrers-only`.
- `--keep-old-files` applies to every file written, including referrer files. An existing file fails the pull; it does not cause the referrer to be skipped.
- `--output -` writes a single file to stdout and cannot be combined with `--include-referrers`, `--referrers-only` or `--artifact-type`, as it already cannot be combined with `--include-subject`.
- Pulling again into the same output directory does not remove `referrers/<digest>/` directories left by an earlier pull, as cleanup only removes what the current pull created. If a referrer was deleted from the registry since, its directory remains on disk. Scripts should take the current set of referrers from the formatted output, not from a listing of `referrers/`.

### Future Work

- A `--depth` option to stop after direct referrers, as in `oras discover`. It can be added later without changing the layout, if the `--artifact-type` filter turns out not to be enough.
- An option to apply `--artifact-type` to the first level only and pull every referrer below a match, for example to pull the SBOMs together with their signatures.

## Implementation

If this proposal is accepted, the implementation will be tracked in new issues, for example:

1. `--include-referrers` and `--referrers-only` with the digest directory layout and the security rules above.
2. `--artifact-type` filtering.
3. The `referrers` and `skippedReferrers` fields in the JSON, go-template and text output, plus documentation.
4. E2E tests: two referrers with the same file name, a referrer with an unnamed layer, an index referrer whose manifests share a file name, an index without `--platform`, `--platform`, `--artifact-type`, `--referrers-only`, no matching referrers, a referrer skipped for path traversal, `--keep-old-files` with an existing referrer file, `--output -` rejecting the new flags, and a registry without the Referrers API.
