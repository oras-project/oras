/*
Copyright The ORAS Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package manifestutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// DockerReferenceDigestAnnotation links a BuildKit attestation manifest in an
// index to the image manifest it describes. Other attestation association
// conventions are not inferred by platform filtering.
// Reference: https://github.com/moby/buildkit/blob/master/docs/attestations/attestation-storage.md
const DockerReferenceDigestAnnotation = "vnd.docker.reference.digest"

// FilterIndex returns the positions of the entries of index kept for platforms, and the
// requested platforms no image matches. Positions, as an index may list a manifest twice.
func FilterIndex(index ocispec.Index, platforms []*ocispec.Platform) (kept []int, unmatched []string) {
	// Find the platform-bearing manifests selected by the request first. This
	// lets us retain associated attestations even when they use unknown/unknown
	// or omit the platform field.
	selected := make(map[int]bool, len(index.Manifests))
	for i, manifest := range index.Manifests {
		if manifest.Annotations[DockerReferenceDigestAnnotation] == "" && manifest.Platform != nil && matchesAnyPlatform(manifest.Platform, platforms) {
			selected[i] = true
		}
	}
	for _, platform := range platforms {
		contains := slices.ContainsFunc(index.Manifests, func(manifest ocispec.Descriptor) bool {
			return manifest.Annotations[DockerReferenceDigestAnnotation] == "" && PlatformMatches(manifest.Platform, platform)
		})
		if !contains {
			unmatched = append(unmatched, FormatPlatform(platform))
		}
	}
	for i, manifest := range index.Manifests {
		if keepsManifest(i, manifest, index.Manifests, selected) {
			kept = append(kept, i)
		}
	}
	return kept, unmatched
}

// AvailablePlatforms returns the distinct platforms of the images in index,
// leaving out BuildKit attestation manifests.
func AvailablePlatforms(index ocispec.Index) []string {
	var platforms []string
	for _, manifest := range index.Manifests {
		if manifest.Platform == nil || manifest.Annotations[DockerReferenceDigestAnnotation] != "" {
			continue
		}
		if platform := FormatPlatform(manifest.Platform); !slices.Contains(platforms, platform) {
			platforms = append(platforms, platform)
		}
	}
	return platforms
}

// keepsManifest reports whether the index entry at position i survives platform
// filtering, given the positions selected by platform matching. BuildKit
// attestations using DockerReferenceDigestAnnotation follow their subject
// manifest. A platform-less entry is retained only when it is not another
// reference to a manifest excluded by platform filtering. Other entries are
// kept only when their own position was selected.
func keepsManifest(i int, manifest ocispec.Descriptor, manifests []ocispec.Descriptor, selected map[int]bool) bool {
	if referenceDigest := manifest.Annotations[DockerReferenceDigestAnnotation]; referenceDigest != "" {
		for j := range manifests {
			if selected[j] && manifests[j].Digest.String() == referenceDigest {
				return true
			}
		}
		return false
	}
	if manifest.Platform == nil {
		for j, candidate := range manifests {
			if candidate.Platform != nil && !selected[j] && candidate.Digest == manifest.Digest {
				return false
			}
		}
		return true
	}
	return selected[i]
}

// FormatPlatform formats platform as os/arch[/variant][:os_version].
func FormatPlatform(platform *ocispec.Platform) string {
	if platform == nil {
		return "<unknown>"
	}
	result := platform.OS + "/" + platform.Architecture
	if platform.Variant != "" {
		result += "/" + platform.Variant
	}
	if platform.OSVersion != "" {
		result += ":" + platform.OSVersion
	}
	return result
}

// matchesAnyPlatform checks if a manifest platform matches any of the specified platforms
func matchesAnyPlatform(manifestPlatform *ocispec.Platform, platforms []*ocispec.Platform) bool {
	return slices.ContainsFunc(platforms, func(platform *ocispec.Platform) bool {
		return PlatformMatches(manifestPlatform, platform)
	})
}

// PlatformMatches checks if two platforms match
func PlatformMatches(manifestPlatform, targetPlatform *ocispec.Platform) bool {
	if manifestPlatform == nil || targetPlatform == nil {
		return false
	}
	if manifestPlatform.OS != targetPlatform.OS || manifestPlatform.Architecture != targetPlatform.Architecture {
		return false
	}

	// An omitted variant or OS version is a wildcard. When supplied, the
	// requested value must match the descriptor exactly.
	if targetPlatform.Variant != "" && manifestPlatform.Variant != targetPlatform.Variant {
		return false
	}
	if targetPlatform.OSVersion != "" && manifestPlatform.OSVersion != targetPlatform.OSVersion {
		return false
	}

	return true
}

// FilterIndexContent rewrites only the manifests array, preserving source key
// order and the raw JSON for all retained descriptors and other index fields.
func FilterIndexContent(indexContent []byte, kept []int) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(indexContent))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, errors.New("index is not a JSON object")
	}
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	var foundManifests bool
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, errors.New("index contains a non-string key")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if key == "manifests" {
			if foundManifests {
				return nil, errors.New("index contains multiple manifests arrays")
			}
			foundManifests = true
			value, err = filterManifestArray(value, kept)
			if err != nil {
				return nil, err
			}
		}
		if buffer.Len() > 1 {
			buffer.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		buffer.Write(encodedKey)
		buffer.WriteByte(':')
		buffer.Write(value)
	}
	if !foundManifests {
		return nil, errors.New("index does not contain a manifests array")
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, errors.New("index contains trailing JSON values")
		}
		return nil, err
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

func filterManifestArray(manifestContent json.RawMessage, kept []int) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(manifestContent))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('[') {
		return nil, errors.New("index manifests is not an array")
	}
	keep := make(map[int]bool, len(kept))
	for _, i := range kept {
		keep[i] = true
	}
	filtered := make([]json.RawMessage, 0, len(kept))
	for i := 0; decoder.More(); i++ {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, err
		}
		var manifest ocispec.Descriptor
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, err
		}
		if keep[i] {
			filtered = append(filtered, raw)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, errors.New("index manifests contains trailing JSON values")
		}
		return nil, err
	}
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for i, raw := range filtered {
		if i > 0 {
			buffer.WriteByte(',')
		}
		buffer.Write(raw)
	}
	buffer.WriteByte(']')
	return buffer.Bytes(), nil
}
