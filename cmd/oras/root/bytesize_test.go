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

package root

import "testing"

func TestParseByteSize(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int64
		wantErr bool
	}{
		{name: "zero", input: "0", want: 0},
		{name: "bytes", input: "1024", want: 1024},
		{name: "bytes suffix", input: "1024B", want: 1024},
		{name: "kib", input: "1KiB", want: 1 << 10},
		{name: "mib", input: "1MiB", want: 1 << 20},
		{name: "gib", input: "10GiB", want: 10 << 30},
		{name: "tib", input: "1TiB", want: 1 << 40},
		{name: "lowercase", input: "10gib", want: 10 << 30},
		{name: "space before unit", input: "10 GiB", want: 10 << 30},
		{name: "surrounding space", input: "  10GiB  ", want: 10 << 30},
		{name: "zero with unit", input: "0GiB", want: 0},
		{name: "empty", input: "", wantErr: true},
		{name: "blank", input: "  ", wantErr: true},
		{name: "negative", input: "-1", wantErr: true},
		{name: "fraction", input: "1.5GiB", wantErr: true},
		{name: "unknown unit", input: "10GB", wantErr: true},
		{name: "short unit", input: "2Ki", wantErr: true},
		{name: "word", input: "nope", wantErr: true},
		{name: "overflow", input: "9223372036854775807KiB", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseByteSize(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseByteSize(%q) = %d, want error", tt.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseByteSize(%q) error = %v", tt.input, err)
			}
			if got != tt.want {
				t.Fatalf("parseByteSize(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}
