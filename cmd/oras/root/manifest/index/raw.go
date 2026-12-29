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

package index

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// indexEntry is an entry of the manifests array of an index.
type indexEntry struct {
	ocispec.Descriptor
	// raw is the JSON of an entry read from an index. It can have fields that
	// ocispec.Descriptor does not define. It is nil for a new entry.
	raw json.RawMessage
}

// UnmarshalJSON implements json.Unmarshaler.
func (e *indexEntry) UnmarshalJSON(data []byte) error {
	e.raw = bytes.Clone(data)
	return json.Unmarshal(data, &e.Descriptor)
}

// parseEntries returns the entries of the manifests array of an index.
func parseEntries(indexBytes []byte) ([]indexEntry, error) {
	var index struct {
		Manifests []indexEntry `json:"manifests"`
	}
	if err := json.Unmarshal(indexBytes, &index); err != nil {
		return nil, err
	}
	return index.Manifests, nil
}

// marshalEntries returns the manifests array with the given entries.
func marshalEntries(entries []indexEntry) (json.RawMessage, error) {
	raws := make([][]byte, 0, len(entries))
	for _, e := range entries {
		raw := e.raw
		if raw == nil {
			var err error
			if raw, err = json.Marshal(e.Descriptor); err != nil {
				return nil, err
			}
		}
		raws = append(raws, raw)
	}
	return slices.Concat([]byte{'['}, bytes.Join(raws, []byte{','}), []byte{']'}), nil
}

// containsEntry reports whether entries already lists the digest.
func containsEntry(entries []indexEntry, dgst digest.Digest) bool {
	return slices.ContainsFunc(entries, func(e indexEntry) bool {
		return e.Digest == dgst
	})
}

// rawIndex is the top-level fields of an index in their original order. Unlike
// ocispec.Index, it keeps the fields that ORAS does not know about.
type rawIndex []rawField

type rawField struct {
	key   string
	value json.RawMessage
}

// parseRawIndex reads the top-level fields of an index.
func parseRawIndex(indexBytes []byte) (rawIndex, error) {
	decoder := json.NewDecoder(bytes.NewReader(indexBytes))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, errors.New("index is not a JSON object")
	}
	var index rawIndex
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, errors.New("index contains a non-string key")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		index = append(index, rawField{key, value})
	}
	return index, nil
}

// find returns the position of the field with the given key, or -1.
func (index rawIndex) find(key string) int {
	return slices.IndexFunc(index, func(f rawField) bool { return f.key == key })
}

// remove removes the field with the given key.
func (index *rawIndex) remove(key string) {
	*index = slices.DeleteFunc(*index, func(f rawField) bool { return f.key == key })
}

// set replaces the value of the field with the given key in place. A new
// field is added where ocispec.Index has it: the artifact type before the
// manifests, and other fields at the end.
func (index *rawIndex) set(key string, value json.RawMessage) {
	i := index.find(key)
	if i < 0 && key == "artifactType" {
		i = index.find("manifests")
	}
	index.remove(key)
	if i < 0 {
		i = len(*index)
	}
	*index = slices.Insert(*index, i, rawField{key, value})
}

// marshal returns the index as compact JSON.
func (index rawIndex) marshal() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for i, f := range index {
		if i > 0 {
			buffer.WriteByte(',')
		}
		key, err := json.Marshal(f.key)
		if err != nil {
			return nil, err
		}
		buffer.Write(key)
		buffer.WriteByte(':')
		buffer.Write(f.value)
	}
	buffer.WriteByte('}')
	var compact bytes.Buffer
	if err := json.Compact(&compact, buffer.Bytes()); err != nil {
		return nil, err
	}
	return compact.Bytes(), nil
}
