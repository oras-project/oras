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

package file

import (
	"errors"
	"fmt"
	"io"
	"os"

	digest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// PrepareManifestContent prepares the content for manifest from the file path
// or stdin.
func PrepareManifestContent(path string) ([]byte, error) {
	return PrepareManifestContentFrom(path, os.Stdin)
}

// PrepareManifestContentFrom prepares the content for manifest from the file
// path or the given stdin reader.
func PrepareManifestContentFrom(path string, stdin io.Reader) ([]byte, error) {
	if path == "" {
		return nil, fmt.Errorf("missing file name")
	}

	var content []byte
	var err error
	if path == "-" {
		content, err = io.ReadAll(stdin)
	} else {
		content, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}

	return content, nil
}

// PrepareBlobContent prepares the content descriptor for blob from the file
// path or stdin. Use the input digest and size if they are provided. For stdin,
// a missing size is -1 and a missing digest is empty.
func PrepareBlobContent(path string, mediaType string, digestString string, size int64) (desc ocispec.Descriptor, rc io.ReadCloser, err error) {
	return PrepareBlobContentFrom(path, mediaType, digestString, size, os.Stdin)
}

// PrepareBlobContentFrom prepares the content descriptor for blob from the file
// path or the given stdin reader.
func PrepareBlobContentFrom(path string, mediaType string, digestString string, size int64, stdin io.Reader) (desc ocispec.Descriptor, rc io.ReadCloser, err error) {
	if path == "" {
		return ocispec.Descriptor{}, nil, errors.New("missing file name")
	}

	// validate digest
	var blobDigest digest.Digest
	if digestString != "" {
		blobDigest, err = digest.Parse(digestString)
		if err != nil {
			return ocispec.Descriptor{}, nil, fmt.Errorf("invalid digest %s: %w", digestString, err)
		}
	}

	// prepares the content descriptor from stdin. The size (-1 when unknown)
	// and the digest (empty when unknown) are left for the caller to compute
	// while pushing, see content.UnsafePusher.
	if path == "-" {
		desc = ocispec.Descriptor{
			MediaType: mediaType,
			Digest:    blobDigest,
			Size:      size,
		}
		var ok bool
		rc, ok = stdin.(io.ReadCloser)
		if !ok {
			rc = io.NopCloser(stdin)
		}
		return desc, rc, nil
	}

	var file *os.File
	file, err = os.Open(path)
	if err != nil {
		return ocispec.Descriptor{}, nil, fmt.Errorf("failed to open %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			_ = file.Close()
		}
	}()

	var fi os.FileInfo
	fi, err = file.Stat()
	if err != nil {
		return ocispec.Descriptor{}, nil, fmt.Errorf("failed to stat %s: %w", path, err)
	}
	if fi.IsDir() {
		return ocispec.Descriptor{}, nil, fmt.Errorf("%s is a directory", path)
	}
	actualSize := fi.Size()
	if size >= 0 && size != actualSize {
		return ocispec.Descriptor{}, nil, fmt.Errorf("input size %d does not match the actual content size %d", size, actualSize)
	}

	if blobDigest == "" {
		blobDigest, err = digest.FromReader(file)
		if err != nil {
			return ocispec.Descriptor{}, nil, err
		}
		if _, err = file.Seek(0, io.SeekStart); err != nil {
			return ocispec.Descriptor{}, nil, err
		}
	}

	return ocispec.Descriptor{
		MediaType: mediaType,
		Digest:    blobDigest,
		Size:      actualSize,
	}, file, nil
}
