# Stream a single file to stdout with `oras pull`

## Overview

This document describes `oras pull --output -`, which writes the content of one file of an artifact to stdout, so that it can be piped to another command.

## Problem Statement & Motivation

`oras pull` can only write files into a directory. To process a file without keeping it on disk, users have to find the digest of its layer and fetch the blob:

```console
oras blob fetch -o - ghcr.io/foo/test@$(oras manifest fetch ghcr.io/foo/test:0.0.1 | jq -r '.layers[0].digest')
```

This takes two commands and `jq`, and it depends on the position of the layer in the manifest. The original request is [#346](https://github.com/oras-project/oras/issues/346), and the design was settled in [#2197](https://github.com/oras-project/oras/issues/2197).

### Goals

- Write one file of an artifact to stdout in one command, without knowing its digest.
- Keep stdout free of anything but the content of that file.

### Non-goals

- Creating a tar archive of an artifact with several files. ORAS would then emit bytes that were never pushed. Such an artifact can be pulled into a directory.
- Writing the manifest config to stdout. `oras manifest fetch-config` does that.
- Pushing from stdin.

## Scenarios

Extract an archive without saving it first:

```console
oras pull --output - localhost:5000/cache:v1 | tar -xz
```

Select one of several files by its name:

```console
oras pull --output - --name openshift-install-artifacts.tar.gz.enc localhost:5000/cache:v1 > out.enc
```

Select a file by the media type of its layer:

```console
oras pull --output - --media-type application/vnd.oci.image.layer.v1.tar+gzip localhost:5000/cache:v1 | tar -xz
```

## Proposal

### Selecting the file

The candidates are the layers that `oras pull` writes as files into a directory: the layers with a name in `org.opencontainers.image.title`. The manifest config and the subject are never candidates. The layers of all the manifests of an index are candidates, unless `--platform` selects one manifest. A file that several manifests share counts once.

Two flags narrow the candidates down. Both can be used together, and only with `--output -`:

- `--name <title>` keeps the file with this name.
- `--media-type <type>` keeps the files whose layer has this media type. It is repeatable or comma-separated.

`--media-type` is also a flag of `oras manifest fetch`, with another meaning: there it lists the manifest media types to accept, and it cannot be used with `--oci-layout`. Here it filters layers, and it works with an OCI image layout.

If exactly one candidate is left, it is written to stdout. Otherwise the command fails before it writes anything to stdout:

```console
$ oras pull --output - localhost:5000/hello:v1
Error: only one file can be written to stdout, but localhost:5000/hello:v1 has 2:
  a.txt  application/vnd.oci.image.layer.v1.tar  sha256:5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03
  b.txt  text/b  sha256:e258d248fda94c63753607f7c4494ee0fcbe92f1a76bfdac795c9d84101eb317
Select one with `--name`, `--media-type`, or pull the files into a directory
```

### Output

The bytes written to stdout are the bytes of the blob as it was pushed. Nothing else is written there: there is no status or metadata output, and the progress bar is off by default.

A directory is pushed as a `tar+gzip` layer. That archive is written as it is, without unpacking, and a note on stderr says so.

### Integrity

The digest of the content is only known at its end, after the bytes have been written to stdout. If the content does not match its digest, the command exits with a non-zero status, as `oras blob fetch --output -` does. A script should check the exit status of `oras pull` before it uses the result, for example with `set -o pipefail`.

### Flags that do not apply

These flags only make sense for files in a directory, so using them with `--output -` is an error: `--keep-old-files`, `--allow-path-traversal`, `--max-unpack-size`, `--config-output` and `--include-subject`. A `--format` other than `text` is an error too.

### Behavior change

Before, `--output -` pulled into a directory named `-`. Use `--output ./-` to do that now.
