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

package option

import (
	"errors"
	"fmt"
	"strings"

	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/repository"
)

// SplitTaggedReference splits a reference in the form of
// <name>:<tag1>,<tag2>,... into the reference with the first tag and the extra
// tags. The extra tags are not validated, see Target.ParseExtraTags.
func SplitTaggedReference(raw string) (reference string, extraTags []string) {
	refs := strings.Split(raw, ",")
	return refs[0], refs[1:]
}

// SplitTaggedReference splits raw into the primary reference and any extra
// tags separated by commas. For an --oci-layout target, commas in the
// filesystem path before the tag or digest separator are preserved.
func (target *Target) SplitTaggedReference(raw string) (reference string, extraTags []string) {
	if !target.IsOCILayout {
		return SplitTaggedReference(raw)
	}
	return splitOCILayoutTaggedReference(raw)
}

func splitOCILayoutTaggedReference(raw string) (string, []string) {
	for i := 0; i < len(raw); i++ {
		if raw[i] != ',' {
			continue
		}
		if hasOCILayoutRef(raw, i) {
			return raw[:i], strings.Split(raw[i+1:], ",")
		}
	}
	return raw, []string{}
}

// hasOCILayoutRef reports whether raw[:comma] already includes the tag or
// digest separator of an --oci-layout reference, meaning raw[comma] begins
// the comma-separated extra tags rather than being part of the path.
func hasOCILayoutRef(raw string, comma int) bool {
	cand, rest := raw[:comma], raw[comma+1:]
	if idx := ociLayoutDigestIndex(cand); idx != -1 {
		// "@" in a parent directory (e.g. "dir@1,2/layout") is followed by a
		// path separator in rest unless cand already holds a complete digest.
		if !strings.ContainsAny(rest, `/\`) || contentutil.IsDigest(cand[idx+1:]) {
			return true
		}
	}
	path, ref, err := fileref.Parse(cand, "")
	if err != nil || len(path) == len(cand) {
		return false
	}
	// ":" in a parent directory (e.g. "dir:1/my,layout:v1") leaves a path
	// separator in ref while the real ":" appears later in rest.
	if strings.ContainsAny(ref, `/\`) && strings.Contains(rest, ":") {
		return false
	}
	return true
}

// ParseExtraTags returns the extra tags to add to the target, without repeats
// and without the tag that the target refers to already. It returns an error if
// any of them is invalid. The target must have been parsed.
func (target *Target) ParseExtraTags(tags []string) ([]string, error) {
	tags = target.UniqueExtraTags(tags)
	if err := ValidateExtraTags(tags); err != nil {
		return nil, err
	}
	return tags, nil
}

// ParseTaggedRepository parses a reference in the form of
// <registry>/<repository>[:<tag1>,<tag2>,...] into the repository and its tags,
// without repeats. A digest is not supported.
func ParseTaggedRepository(raw string) (string, []string, error) {
	// validate input
	if raw == "" {
		return "", nil, errors.New("artifact reference cannot be empty")
	}
	// reject digest references early
	if strings.ContainsRune(raw, '@') {
		return "", nil, fmt.Errorf("digest references are not supported: %q", raw)
	}
	mainRef, extraTags := SplitTaggedReference(raw)
	// A trailing ':' denotes an empty tag. oras-go v3 rejects it as a missing
	// tag, so strip it before parsing; an empty main tag combined with extra
	// tags is still rejected below.
	mainRef = strings.TrimSuffix(mainRef, ":")

	// validate repository
	parsedRepo, err := repository.ParseReference(mainRef)
	if err != nil {
		return "", nil, fmt.Errorf("invalid reference %q: %w", mainRef, err)
	}
	mainTag := parsedRepo.Tag
	parsedRepo.Tag = "" // clear the tag
	repo := parsedRepo.String()
	if mainTag == "" && len(extraTags) == 0 {
		// no tags
		return repo, nil, nil
	}

	// validate each tag
	tags := UniqueTags(append([]string{mainTag}, extraTags...))
	for _, tag := range tags {
		if tag == "" {
			return "", nil, fmt.Errorf("empty tag in reference %q", raw)
		}
		if err := validateTag(tag); err != nil {
			return "", nil, fmt.Errorf("invalid tag %q in reference %q: %w", tag, raw, err)
		}
	}
	return repo, tags, nil
}
