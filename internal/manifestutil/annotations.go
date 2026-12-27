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
	"fmt"
	"maps"
	"slices"

	"oras.land/oras/internal/jsonutil"
)

const annotationsField = "annotations"

// Annotations returns the annotations of the manifest content.
func Annotations(content []byte) (map[string]string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	var annotations map[string]string
	if raw, ok := fields[annotationsField]; ok {
		if err := json.Unmarshal(raw, &annotations); err != nil {
			return nil, fmt.Errorf("invalid manifest annotations: %w", err)
		}
	}
	return annotations, nil
}

// SetAnnotations replaces the annotations of the manifest content. All other
// bytes, including unknown fields, are kept as they are.
func SetAnnotations(content []byte, annotations map[string]string) ([]byte, error) {
	current, err := Annotations(content)
	if err != nil {
		return nil, err
	}
	if maps.Equal(current, annotations) {
		return content, nil
	}
	if err := jsonutil.CheckDuplicateKeys(content); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	if len(annotations) == 0 {
		return setMember(content, annotationsField, nil)
	}

	object := []byte("{}")
	if len(current) != 0 {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(content, &fields); err != nil {
			return nil, err
		}
		object = fields[annotationsField]
	}
	for _, key := range slices.Sorted(maps.Keys(current)) {
		if _, ok := annotations[key]; !ok {
			if object, err = setMember(object, key, nil); err != nil {
				return nil, err
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(annotations)) {
		value := annotations[key]
		if old, ok := current[key]; ok && old == value {
			continue
		}
		quoted, err := quote(value)
		if err != nil {
			return nil, err
		}
		if object, err = setMember(object, key, quoted); err != nil {
			return nil, err
		}
	}
	return setMember(content, annotationsField, object)
}

// setMember sets the member of the JSON object with the given key to the JSON
// value, or removes it if value is nil. All other bytes are kept as they are.
func setMember(object []byte, key string, value []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(object))
	if token, err := decoder.Token(); err != nil {
		return nil, err
	} else if token != json.Delim('{') {
		return nil, fmt.Errorf("invalid manifest: expected a JSON object but got %v", token)
	}
	start := decoder.InputOffset()
	end := start // where the previous member ends
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var current json.RawMessage
		if err := decoder.Decode(&current); err != nil {
			return nil, err
		}
		next := decoder.InputOffset()
		if name != key {
			end = next
			continue
		}
		if value != nil {
			return slices.Concat(object[:next-int64(len(current))], value, object[next:]), nil
		}
		if end == start && decoder.More() {
			// the first member is removed with the comma after it
			next += int64(bytes.IndexByte(object[next:], ',')) + 1
		}
		return slices.Concat(object[:end], object[next:]), nil
	}
	if value == nil {
		return object, nil
	}
	name, err := quote(key)
	if err != nil {
		return nil, err
	}
	member := slices.Concat(name, []byte(":"), value)
	if end != start {
		member = slices.Concat([]byte(","), member)
	}
	return slices.Concat(object[:end], member, object[end:]), nil
}

// quote returns s as a JSON string without escaping HTML characters.
func quote(s string) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
