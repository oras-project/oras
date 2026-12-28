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
	"errors"
	"testing"

	"oras.land/oras/internal/jsonutil"
)

func TestSetAnnotations(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		annotations map[string]string
		want        string
	}{
		{
			name:        "add to a manifest without annotations",
			content:     `{"schemaVersion":2,"layers":[]}`,
			annotations: map[string]string{"b": "2", "a": "1"},
			want:        `{"schemaVersion":2,"layers":[],"annotations":{"a":"1","b":"2"}}`,
		},
		{
			name:        "add to an empty object",
			content:     `{}`,
			annotations: map[string]string{"a": "1"},
			want:        `{"annotations":{"a":"1"}}`,
		},
		{
			name:        "add to null annotations",
			content:     `{"annotations":null,"x":1}`,
			annotations: map[string]string{"a": "1"},
			want:        `{"annotations":{"a":"1"},"x":1}`,
		},
		{
			name:        "keep field order, numbers, escapes and white space",
			content:     "{\n  \"z\": 12345678901234567890.10,\n  \"annotations\": {\n    \"b\": \"\\u003ckeep\\u003e\",\n    \"a\": \"old\"\n  },\n  \"html\": \"<&>\\u003c\",\n  \"e\": 1e3\n}\n",
			annotations: map[string]string{"a": "<new&>", "b": "<keep>"},
			want:        "{\n  \"z\": 12345678901234567890.10,\n  \"annotations\": {\n    \"b\": \"\\u003ckeep\\u003e\",\n    \"a\": \"<new&>\"\n  },\n  \"html\": \"<&>\\u003c\",\n  \"e\": 1e3\n}\n",
		},
		{
			name:        "set an empty value",
			content:     `{"annotations":{"a":"1"}}`,
			annotations: map[string]string{"a": ""},
			want:        `{"annotations":{"a":""}}`,
		},
		{
			name:        "remove the first, a middle and the last annotation",
			content:     `{"annotations":{ "a":"1", "b":"2" , "c":"3", "d":"4", "e":"5" }}`,
			annotations: map[string]string{"b": "2", "d": "4"},
			want:        `{"annotations":{ "b":"2", "d":"4" }}`,
		},
		{
			name:    "remove all annotations in the last field",
			content: "{\n  \"schemaVersion\": 2,\n  \"annotations\": {\"a\": \"1\"}\n}",
			want:    "{\n  \"schemaVersion\": 2\n}",
		},
		{
			name:    "remove all annotations in the first field",
			content: `{"annotations":{"a":"1"} , "schemaVersion":2}`,
			want:    `{ "schemaVersion":2}`,
		},
		{
			name:    "remove all annotations in the only field",
			content: `{"annotations":{"a":"1"}}`,
			want:    `{}`,
		},
		{
			name:        "nested annotations are not changed",
			content:     `{"config":{"annotations":{"a":"config"}},"annotations":{"a":"1"},"layers":[{"annotations":{"a":"layer"}}]}`,
			annotations: map[string]string{"a": "2"},
			want:        `{"config":{"annotations":{"a":"config"}},"annotations":{"a":"2"},"layers":[{"annotations":{"a":"layer"}}]}`,
		},
		{
			name:        "unchanged",
			content:     `{ "annotations" : { "b":"\u003c", "a":"1" } }`,
			annotations: map[string]string{"a": "1", "b": "<"},
			want:        `{ "annotations" : { "b":"\u003c", "a":"1" } }`,
		},
		{
			name:    "unchanged empty annotations",
			content: `{"annotations":{}}`,
			want:    `{"annotations":{}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SetAnnotations([]byte(tt.content), tt.annotations)
			if err != nil {
				t.Fatalf("SetAnnotations() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("SetAnnotations() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSetAnnotations_invalid(t *testing.T) {
	for _, content := range []string{``, `[]`, `null`, `{"a":1}}`, `{"annotations":[]}`, `{"annotations":{"a":1}}`} {
		if _, err := SetAnnotations([]byte(content), map[string]string{"b": "2"}); err == nil {
			t.Errorf("SetAnnotations(%s) error = nil, want an error", content)
		}
	}
	for _, content := range []string{
		`{"annotations":{"a":"1"},"annotations":{"c":"3"}}`,
		`{"annotations":{"a":"1","a":"2"}}`,
	} {
		if _, err := SetAnnotations([]byte(content), map[string]string{"b": "2"}); !errors.Is(err, jsonutil.ErrDuplicateKey) {
			t.Errorf("SetAnnotations(%s) error = %v, want %v", content, err, jsonutil.ErrDuplicateKey)
		}
	}
}
