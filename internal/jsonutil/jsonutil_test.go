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

package jsonutil

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckDuplicateKeys(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantDup bool
		// wantErr is "" for no error, "*" for any error, or a substring of
		// the error message
		wantErr string
	}{
		{name: "scalar", data: `"value"`},
		{name: "no duplicates", data: `{"a":{"k":"1"},"b":[{"k":"2"}]}`},
		{name: "same key in different objects", data: `{"a":{"k":"1"},"b":{"k":"2"}}`},
		{name: "keys differing in case", data: `{"k":"1","K":"2"}`},
		{name: "array without duplicates", data: `[{"k":"1"},{"k":"2"}]`},
		{name: "duplicate top-level key", data: `{"k":"1","k":"2"}`, wantDup: true, wantErr: `duplicate key "k"`},
		{name: "duplicate escaped key", data: `{"k":"1","\u006b":"2"}`, wantDup: true, wantErr: `duplicate key "k"`},
		{name: "duplicate nested key", data: `{"a":{"k":"1","k":"2"}}`, wantDup: true, wantErr: `duplicate key "k" in "a"`},
		{name: "duplicate inside an array", data: `{"a":[{"k":"1","k":"2"}]}`, wantDup: true, wantErr: `duplicate key "k" in "a"`},
		{name: "duplicate in a top-level array", data: `[{"k":"1","k":"2"}]`, wantDup: true, wantErr: `duplicate key "k"`},
		{name: "empty input", data: ``, wantErr: "*"},
		{name: "invalid key", data: `{1:"2"}`, wantErr: "*"},
		{name: "unterminated object", data: `{"k":"1"`, wantErr: "*"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckDuplicateKeys([]byte(tt.data))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("CheckDuplicateKeys() error = %v, want nil", err)
				}
				return
			}
			if err == nil || tt.wantErr != "*" && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CheckDuplicateKeys() error = %v, want %q", err, tt.wantErr)
			}
			if got := errors.Is(err, ErrDuplicateKey); got != tt.wantDup {
				t.Fatalf("CheckDuplicateKeys() error = %v, want ErrDuplicateKey %v", err, tt.wantDup)
			}
		})
	}
}
