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
	"bytes"
	"testing"

	"github.com/spf13/pflag"
)

func TestDeprecatedVerbose_ApplyFlags(t *testing.T) {
	const deprecation = "Flag --verbose has been deprecated, and will be removed in a future release.\n"
	tests := []struct {
		name       string
		args       []string
		want       bool
		wantOutput string
	}{
		{name: "default", want: true},
		{name: "long flag", args: []string{"--verbose"}, want: true, wantOutput: deprecation},
		{name: "shorthand", args: []string{"-v"}, want: true, wantOutput: deprecation},
		{name: "long flag turned off", args: []string{"--verbose=false"}, want: false, wantOutput: deprecation},
		{name: "shorthand turned off", args: []string{"-v=false"}, want: false, wantOutput: deprecation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts struct{ DeprecatedVerbose }
			var output bytes.Buffer
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			fs.SetOutput(&output)
			ApplyFlags(&opts, fs)
			if err := fs.Parse(tt.args); err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if opts.Verbose != tt.want {
				t.Errorf("Verbose = %v, want %v", opts.Verbose, tt.want)
			}
			if got := output.String(); got != tt.wantOutput {
				t.Errorf("output = %q, want %q", got, tt.wantOutput)
			}
		})
	}
}

func TestDeprecatedVerbose_ApplyFlags_description(t *testing.T) {
	tests := []struct {
		name        string
		description string
		want        string
	}{
		{name: "default", want: "print status output for unnamed blobs"},
		{name: "custom", description: "display full metadata of referrers", want: "display full metadata of referrers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := DeprecatedVerbose{VerboseDescription: tt.description}
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			opts.ApplyFlags(fs)
			if got := fs.Lookup("verbose").Usage; got != tt.want {
				t.Errorf("usage = %q, want %q", got, tt.want)
			}
		})
	}
}
