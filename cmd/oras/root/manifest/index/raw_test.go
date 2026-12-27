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
	"testing"
)

func Test_rawIndex_set(t *testing.T) {
	tests := []struct {
		name    string
		content string
		key     string
		want    string
	}{
		{
			name:    "replace in place",
			content: `{"a":1,"annotations":{},"b":2}`,
			key:     "annotations",
			want:    `{"a":1,"annotations":"new","b":2}`,
		},
		{
			name:    "replace a repeated field once",
			content: `{"annotations":{},"a":1,"annotations":{}}`,
			key:     "annotations",
			want:    `{"annotations":"new","a":1}`,
		},
		{
			name:    "add at the end",
			content: `{"manifests":[],"a":1}`,
			key:     "annotations",
			want:    `{"manifests":[],"a":1,"annotations":"new"}`,
		},
		{
			name:    "add the artifact type before the manifests",
			content: `{"a":1,"manifests":[]}`,
			key:     "artifactType",
			want:    `{"a":1,"artifactType":"new","manifests":[]}`,
		},
		{
			name:    "add the artifact type without manifests",
			content: `{"a":1}`,
			key:     "artifactType",
			want:    `{"a":1,"artifactType":"new"}`,
		},
		{
			name:    "add to an empty index",
			content: `{}`,
			key:     "manifests",
			want:    `{"manifests":"new"}`,
		},
		{
			name:    "write formatted content as compact JSON",
			content: "{\n  \"a\": [\n    1.0,\n    \"x & y\"\n  ]\n}\n",
			key:     "annotations",
			want:    `{"a":[1.0,"x & y"],"annotations":"new"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			index, err := parseRawIndex([]byte(tt.content))
			if err != nil {
				t.Fatalf("parseRawIndex() error = %v", err)
			}
			index.set(tt.key, []byte(`"new"`))
			got, err := index.marshal()
			if err != nil {
				t.Fatalf("marshal() error = %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("marshal() = %s, want %s", got, tt.want)
			}
		})
	}
}

func Test_parseRawIndex_errors(t *testing.T) {
	for _, content := range []string{``, `null`, `[]`, `{"a"`, `{"a":}`, `{1:2}`} {
		t.Run(content, func(t *testing.T) {
			if _, err := parseRawIndex([]byte(content)); err == nil {
				t.Error("parseRawIndex() error = nil, want an error")
			}
		})
	}
}
