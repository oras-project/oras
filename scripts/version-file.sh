#!/usr/bin/env bash
# Copyright The ORAS Authors.
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
# http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Sourced by release.sh and release-pr.sh, so both edit the version file the
# same way that release-tag.yml checks it.

# set_release_version <file> <version> sets Version to <version> (without the
# "v") and clears BuildMetadata in <file>, usually internal/version/version.go.
set_release_version() {
    local file="$1" version="$2"
    sed -i.bak -E "s/Version = \"[^\"]+\"/Version = \"${version}\"/" "$file"
    sed -i.bak -E "s/BuildMetadata = \"[^\"]*\"/BuildMetadata = \"\"/" "$file"
    rm -f "${file}.bak"
}
