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
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestMarkStability(t *testing.T) {
	for _, tt := range []struct {
		level       string
		markFlag    func(*pflag.FlagSet, string)
		markCommand func(*cobra.Command)
	}{
		{"Experimental", MarkExperimental, MarkCommandExperimental},
		{"Preview", MarkPreview, MarkCommandPreview},
	} {
		t.Run(tt.level, func(t *testing.T) {
			prefix := "[" + tt.level + "] "
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			fs.Bool("test", false, "flag usage\nsecond line")
			flag := fs.Lookup("test")
			if got := FlagStability(flag); got != "" {
				t.Errorf("unmarked flag stability = %q, want empty", got)
			}
			flag.Annotations = map[string][]string{"other": {"value"}}

			tt.markFlag(fs, "test")

			if got := FlagStability(flag); got != tt.level {
				t.Errorf("flag stability = %q, want %q", got, tt.level)
			}
			if want := prefix + "flag usage\nsecond line"; flag.Usage != want {
				t.Errorf("flag usage = %q, want %q", flag.Usage, want)
			}
			if got := flag.Annotations["other"]; len(got) != 1 || got[0] != "value" {
				t.Errorf("unrelated flag annotation = %q, want [value]", got)
			}

			cmd := &cobra.Command{Short: "short"}
			if got := CommandStability(cmd); got != "" {
				t.Errorf("unmarked command stability = %q, want empty", got)
			}

			tt.markCommand(cmd)

			if got := CommandStability(cmd); got != tt.level {
				t.Errorf("command stability = %q, want %q", got, tt.level)
			}
			if want := prefix + "short"; cmd.Short != want {
				t.Errorf("command Short = %q, want %q", cmd.Short, want)
			}
			if cmd.Long != "" {
				t.Errorf("command Long = %q, want empty", cmd.Long)
			}

			cmd = &cobra.Command{
				Short:       "short",
				Long:        "long\nsecond line",
				Annotations: map[string]string{"other": "value"},
			}
			tt.markCommand(cmd)
			if want := prefix + "long\nsecond line"; cmd.Long != want {
				t.Errorf("command Long = %q, want %q", cmd.Long, want)
			}
			if got := cmd.Annotations["other"]; got != "value" {
				t.Errorf("unrelated command annotation = %q, want value", got)
			}
		})
	}
}

func TestMarkStabilityUnknownFlag(t *testing.T) {
	defer func() {
		message, ok := recover().(string)
		if !ok || !strings.Contains(message, `unknown flag "missing"`) {
			t.Errorf("panic message = %q, want it to identify the unknown flag", message)
		}
	}()
	MarkExperimental(pflag.NewFlagSet("test", pflag.ContinueOnError), "missing")
}
