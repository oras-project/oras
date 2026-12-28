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
	"maps"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func parseAnnotationUpdate(t *testing.T, args ...string) (*AnnotationUpdate, error) {
	t.Helper()
	opts := &AnnotationUpdate{}
	cmd := &cobra.Command{}
	opts.ApplyFlags(cmd.Flags())
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	return opts, opts.Parse(cmd)
}

func TestAnnotationUpdate_Parse_invalid(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"set and removed", []string{"--annotation", "a=1", "--remove-annotation", "b", "--remove-annotation", "a"}, `annotation "a" cannot be both set and removed`},
		{"set to empty and removed", []string{"--annotation", "a=", "--remove-annotation", "a"}, `annotation "a" cannot be both set and removed`},
		{"invalid annotation", []string{"--annotation", "a", "--remove-annotation", "b"}, errAnnotationFormat.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseAnnotationUpdate(t, tt.args...); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("AnnotationUpdate.Parse() error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestAnnotationUpdate_UpdateAnnotations(t *testing.T) {
	opts, err := parseAnnotationUpdate(t, "-a", "a=2", "-a", "c=", "--remove-annotation", "b", "--remove-annotation", "b")
	if err != nil {
		t.Fatal(err)
	}
	existing := map[string]string{"a": "1", "b": "1", "d": "1"}
	got, err := opts.UpdateAnnotations(existing)
	if err != nil {
		t.Fatalf("UpdateAnnotations() error = %v", err)
	}
	if want := map[string]string{"a": "2", "c": "", "d": "1"}; !maps.Equal(got, want) {
		t.Errorf("UpdateAnnotations() = %v, want %v", got, want)
	}
	if want := map[string]string{"a": "1", "b": "1", "d": "1"}; !maps.Equal(existing, want) {
		t.Errorf("existing annotations = %v, want %v", existing, want)
	}
	if _, err := opts.UpdateAnnotations(nil); err == nil || err.Error() != `annotation "b" does not exist` {
		t.Errorf("UpdateAnnotations() error = %v, want an error for the missing annotation", err)
	}
}
