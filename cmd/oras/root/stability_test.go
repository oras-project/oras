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

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"oras.land/oras/cmd/oras/internal/option"
)

func TestStabilityHelp(t *testing.T) {
	check := func(name, usage, level string) {
		t.Helper()
		switch level {
		case "":
		case option.Experimental, option.Preview:
			var found bool
			usage, found = strings.CutPrefix(usage, "["+level+"] ")
			if !found {
				t.Errorf("%s: missing [%s] prefix in %q", name, level, usage)
			}
		default:
			t.Errorf("%s: unknown stability level %q", name, level)
		}
		if strings.Contains(usage, "[Experimental]") || strings.Contains(usage, "[Preview]") {
			t.Errorf("%s: unexpected stability prefix in %q", name, usage)
		}
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		path := cmd.CommandPath()
		level := option.CommandStability(cmd)
		check(path+" Short", cmd.Short, level)
		if cmd.Long != "" {
			check(path+" Long", cmd.Long, level)
		}
		cmd.LocalFlags().VisitAll(func(flag *pflag.Flag) {
			check(path+" --"+flag.Name, flag.Usage, option.FlagStability(flag))
		})
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(New())
}

func TestStabilityCommand(t *testing.T) {
	root := New()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"stability"})
	cmd, err := root.ExecuteC()
	if err != nil {
		t.Fatal(err)
	}
	if !cmd.Hidden {
		t.Error("stability command is visible")
	}

	var rows []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		rows = append(rows, strings.Join(strings.Fields(line), " "))
	}
	if rows[0] != "NAME STABILITY" {
		t.Errorf("header = %q, want NAME STABILITY", rows[0])
	}
	previous := 0
	for _, want := range []string{
		"oras backup Experimental",
		"oras blob fetch --resume Experimental",
		"oras cp --from-oci-layout-path Experimental",
		"oras cp --include-referrers Preview",
		"oras discover --no-tty Preview",
		"oras manifest index Experimental",
		"oras manifest index create Experimental",
	} {
		index := slices.Index(rows, want)
		if index == -1 {
			t.Errorf("missing row %q", want)
		} else if index <= previous {
			t.Errorf("row %q is out of command order", want)
		} else {
			previous = index
		}
	}
}
