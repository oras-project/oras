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

import "github.com/spf13/pflag"

const (
	verboseFlag               = "verbose"
	verboseShorthand          = "v"
	verboseDeprecationMessage = "and will be removed in a future release."
	defaultVerboseDescription = "print status output for unnamed blobs"
)

// DeprecatedVerbose option struct for commands whose output still depends on
// the deprecated verbose flag. Commands that ignore the flag use
// AddDeprecatedVerboseFlag instead.
type DeprecatedVerbose struct {
	// Verbose is the value of the flag, true unless the user turns it off.
	Verbose bool
	// VerboseDescription replaces the default usage text of the flag. Set it
	// before calling ApplyFlags.
	VerboseDescription string
}

// ApplyFlags applies flags to a command flag set.
func (opts *DeprecatedVerbose) ApplyFlags(fs *pflag.FlagSet) {
	description := opts.VerboseDescription
	if description == "" {
		description = defaultVerboseDescription
	}
	fs.BoolVarP(&opts.Verbose, verboseFlag, verboseShorthand, true, description)
	_ = fs.MarkDeprecated(verboseFlag, verboseDeprecationMessage)
}

// AddDeprecatedVerboseFlag adds the deprecated verbose flag to a command
func AddDeprecatedVerboseFlag(flags *pflag.FlagSet) {
	// ignoring the variable of the verbose flag, since we will not use it
	_ = flags.BoolP(verboseFlag, verboseShorthand, false, "verbose output")
	_ = flags.MarkDeprecated(verboseFlag, verboseDeprecationMessage)
}
