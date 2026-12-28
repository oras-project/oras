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
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	Experimental = "Experimental"
	Preview      = "Preview"

	stabilityAnnotation = "oras.land/stability"
)

// MarkExperimental marks a flag as experimental and prefixes its usage text.
func MarkExperimental(fs *pflag.FlagSet, name string) {
	markFlag(fs, name, Experimental)
}

// MarkPreview marks a flag as preview and prefixes its usage text.
func MarkPreview(fs *pflag.FlagSet, name string) {
	markFlag(fs, name, Preview)
}

func markFlag(fs *pflag.FlagSet, name, level string) {
	flag := fs.Lookup(name)
	if flag == nil {
		panic(fmt.Sprintf("cannot mark stability of unknown flag %q", name))
	}
	if flag.Annotations == nil {
		flag.Annotations = make(map[string][]string)
	}
	flag.Annotations[stabilityAnnotation] = []string{level}
	flag.Usage = "[" + level + "] " + flag.Usage
}

// MarkCommandExperimental marks a command as experimental and prefixes its descriptions.
func MarkCommandExperimental(cmd *cobra.Command) {
	markCommand(cmd, Experimental)
}

// MarkCommandPreview marks a command as preview and prefixes its descriptions.
func MarkCommandPreview(cmd *cobra.Command) {
	markCommand(cmd, Preview)
}

func markCommand(cmd *cobra.Command, level string) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations[stabilityAnnotation] = level
	prefix := "[" + level + "] "
	cmd.Short = prefix + cmd.Short
	if cmd.Long != "" {
		cmd.Long = prefix + cmd.Long
	}
}

// FlagStability returns the flag's annotated stability level, or an empty string.
func FlagStability(flag *pflag.Flag) string {
	if values := flag.Annotations[stabilityAnnotation]; len(values) == 1 {
		return values[0]
	}
	return ""
}

// CommandStability returns the command's annotated stability level, or an empty string.
func CommandStability(cmd *cobra.Command) string {
	return cmd.Annotations[stabilityAnnotation]
}
