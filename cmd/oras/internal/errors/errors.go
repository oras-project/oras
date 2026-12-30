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

package errors

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Exit codes returned by the CLI.
const (
	ExitCodeOK       = 0
	ExitCodeError    = 1
	ExitCodeUsage    = 2
	ExitCodeCanceled = 130
)

// OperationType stands for certain type of operations.
type OperationType int

const (
	// OperationTypeParseArtifactReference represents parsing artifact
	// reference operation.
	OperationTypeParseArtifactReference OperationType = iota + 1
)

// RegistryErrorPrefix is the commandline prefix for errors from registry.
const RegistryErrorPrefix = "Error response from registry:"

// UnsupportedFormatTypeError generates the error message for an invalid type.
type UnsupportedFormatTypeError string

// Error implements the error interface.
func (e UnsupportedFormatTypeError) Error() string {
	return "unsupported format type: " + string(e)
}

// Error is the error type for CLI error messaging.
type Error struct {
	OperationType  OperationType
	Err            error
	Usage          string
	Recommendation string
	// Code is the process exit code for this error. Zero means ExitCodeError.
	Code int
}

// Unwrap implements the errors.Wrapper interface.
func (o *Error) Unwrap() error {
	return o.Err
}

// Error implements the error interface.
func (o *Error) Error() string {
	ret := o.Err.Error()
	if o.Usage != "" {
		ret += fmt.Sprintf("\nUsage: %s", o.Usage)
	}
	if o.Recommendation != "" {
		ret += fmt.Sprintf("\n%s", o.Recommendation)
	}
	return ret
}

// Usage marks err as a command usage error, giving it exit code
// ExitCodeUsage. An existing *Error keeps its type and message and has its
// code set; any other error is wrapped in an *Error.
func Usage(err error) error {
	if err == nil {
		return nil
	}
	var oerr *Error
	if errors.As(err, &oerr) {
		oerr.Code = ExitCodeUsage
		return err
	}
	return &Error{
		Err:  err,
		Code: ExitCodeUsage,
	}
}

// ExitCode maps an error returned by a command to the process exit code.
//
// Cancellation is 130 and command usage errors are 2; every other error is 1.
// A usage error is an *Error with Code set or with a Usage line, or any error
// that a parser marked with Usage.
func ExitCode(err error) int {
	if err == nil {
		return ExitCodeOK
	}
	if errors.Is(err, context.Canceled) {
		return ExitCodeCanceled
	}
	var oerr *Error
	if errors.As(err, &oerr) {
		if oerr.Code != 0 {
			return oerr.Code
		}
		if oerr.Usage != "" {
			return ExitCodeUsage
		}
	}
	return ExitCodeError
}

// CheckArgs checks the args with the checker function.
func CheckArgs(checker func(args []string) (bool, string), Usage string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if ok, text := checker(args); !ok {
			return &Error{
				Err:            fmt.Errorf(`%q requires %s but got %d`, cmd.CommandPath(), text, len(args)),
				Usage:          fmt.Sprintf("%s %s", cmd.Parent().CommandPath(), cmd.Use),
				Recommendation: fmt.Sprintf(`Please specify %s as %s. Run "%s -h" for more options and examples`, text, Usage, cmd.CommandPath()),
				Code:           ExitCodeUsage,
			}
		}
		return nil
	}
}

// Modifier modifies the error during cmd execution.
type Modifier interface {
	ModifyError(cmd *cobra.Command, err error) (modified bool, modifiedErr error)
}

// Command returns an error-handled cobra command. Errors from Args, PreRunE and
// RunE are all passed to handler, so set them before calling Command.
func Command(cmd *cobra.Command, handler Modifier) *cobra.Command {
	modify := func(cmd *cobra.Command, err error) error {
		if err != nil {
			_, err = handler.ModifyError(cmd, err)
		}
		return err
	}
	wrap := func(run func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
		if run == nil {
			return nil
		}
		return func(cmd *cobra.Command, args []string) error {
			return modify(cmd, run(cmd, args))
		}
	}
	cmd.Args = wrap(cmd.Args)
	cmd.PreRunE = wrap(cmd.PreRunE)
	cmd.RunE = wrap(cmd.RunE)
	return cmd
}

// ReportErrResp returns the inner error message from errResp.Errors.
// If errResp.Errors is empty, it returns the original errResp.
func ReportErrResp(errResp *errcode.ErrorResponse) error {
	if len(errResp.Errors) == 0 {
		// Example error string:
		// GET "registry.example.com/v2/_catalog": response status code 401: 401
		return errResp
	}
	// Example error string:
	// unauthorized: authentication required
	return errResp.Errors
}

// RecommendationOf returns the recommendation of the first *Error in the
// chain of err, or "" if there is none. Error handlers that rebuild an error
// from a wrapped *errcode.ErrorResponse use it to keep the recommendation
// that the command attached.
func RecommendationOf(err error) string {
	var oerr *Error
	if errors.As(err, &oerr) {
		return oerr.Recommendation
	}
	return ""
}

// UnwrapCopyError extracts the underlying error from an oras.CopyError.
// If err is of type *oras.CopyError, it returns the inner error (copyErr.Err).
// Otherwise, it returns the original error unchanged.
func UnwrapCopyError(err error) error {
	var copyErr *oras.CopyError
	if errors.As(err, &copyErr) {
		return copyErr.Err
	}
	return err
}

// TrimErrBasicCredentialNotFound trims the credentials from err.
// If err does not wrap auth.ErrBasicCredentialNotFound, err is returned unchanged.
func TrimErrBasicCredentialNotFound(err error) error {
	if !errors.Is(err, auth.ErrBasicCredentialNotFound) {
		return err
	}
	toTrim := err
	inner := err
	for {
		if next := errors.Unwrap(inner); next != nil {
			toTrim = inner
			inner = next
			continue
		}
		var multiUnwrapper interface{ Unwrap() []error }
		if errors.As(inner, &multiUnwrapper) {
			var found bool
			for _, errItem := range multiUnwrapper.Unwrap() {
				if errors.Is(errItem, auth.ErrBasicCredentialNotFound) {
					toTrim = errItem
					inner = errItem
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		break
	}
	return reWrap(err, toTrim, auth.ErrBasicCredentialNotFound)
}

// reWrap re-wraps outer to inner by trimming out mid, returns inner if extraction fails.
// +---------- outer ----------+      +------ outer ------+
// |         +---- mid ----+   |      |                   |
// |         |    inner    |   |  =>  |       inner       |
// |         +-------------+   |      |                   |
// +---------------------------+      +-------------------+
func reWrap(outer, mid, inner error) error {
	msgOuter := outer.Error()
	msgMid := mid.Error()
	if idx := strings.Index(msgOuter, msgMid); idx > 0 {
		return fmt.Errorf("%s%w", msgOuter[:idx], inner)
	}
	return inner
}

// NewErrEmptyTagOrDigest creates a new error based on the reference string.
func NewErrEmptyTagOrDigest(ref string, cmd *cobra.Command, needsTag bool) error {
	form := `"<name>@<digest>"`
	errMsg := `no digest specified`
	if needsTag {
		form = fmt.Sprintf(`"<name>:<tag>" or %s`, form)
		errMsg = "no tag or digest specified"
	}
	return &Error{
		OperationType:  OperationTypeParseArtifactReference,
		Err:            fmt.Errorf(`"%s": %s`, ref, errMsg),
		Usage:          fmt.Sprintf("%s %s", cmd.Parent().CommandPath(), cmd.Use),
		Recommendation: fmt.Sprintf(`Please specify a reference in the form of %s. Run "%s -h" for more options and examples`, form, cmd.CommandPath()),
		Code:           ExitCodeUsage,
	}
}

// CheckMutuallyExclusiveFlags checks if any mutually exclusive flags are used
// at the same time, returns an error when detecting used exclusive flags.
func CheckMutuallyExclusiveFlags(fs *pflag.FlagSet, exclusiveFlagSet ...string) error {
	changedFlags, _ := checkChangedFlags(fs, exclusiveFlagSet...)
	if len(changedFlags) >= 2 {
		flags := strings.Join(changedFlags, ", ")
		return Usage(fmt.Errorf("%s cannot be used at the same time", flags))
	}
	return nil
}

// CheckRequiredTogetherFlags checks if any flags required together are all used,
// returns an error when detecting any flags not used while other flags have been used.
func CheckRequiredTogetherFlags(fs *pflag.FlagSet, requiredTogetherFlags ...string) error {
	changed, unchanged := checkChangedFlags(fs, requiredTogetherFlags...)
	unchangedCount := len(unchanged)
	if unchangedCount != 0 && unchangedCount != len(requiredTogetherFlags) {
		changed := strings.Join(changed, ", ")
		unchanged := strings.Join(unchanged, ", ")
		return Usage(fmt.Errorf("%s must be used in conjunction with %s", changed, unchanged))
	}
	return nil
}

// CheckRequiredFlags returns a usage error when any of the named flags was not
// set on the command line. Cobra validates required flags outside
// FlagErrorFunc, so commands check them here to report exit code 2.
func CheckRequiredFlags(fs *pflag.FlagSet, requiredFlags ...string) error {
	var missing []string
	for _, flag := range requiredFlags {
		if !fs.Changed(flag) {
			missing = append(missing, flag)
		}
	}
	if len(missing) > 0 {
		return Usage(fmt.Errorf(`required flag(s) "%s" not set`, strings.Join(missing, `", "`)))
	}
	return nil
}

func checkChangedFlags(fs *pflag.FlagSet, flagSet ...string) (changedFlags []string, unchangedFlags []string) {
	for _, flagName := range flagSet {
		if fs.Changed(flagName) {
			changedFlags = append(changedFlags, fmt.Sprintf("--%s", flagName))
		} else {
			unchangedFlags = append(unchangedFlags, fmt.Sprintf("--%s", flagName))
		}
	}
	return
}
