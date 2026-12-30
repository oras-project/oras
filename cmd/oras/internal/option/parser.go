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
	"errors"
	"io/fs"
	"iter"
	"reflect"

	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

// FlagParser parses flags in an option.
type FlagParser interface {
	Parse(cmd *cobra.Command) error
}

// Parse calls Parse on the applicable fields of the passed-in option pointer,
// in the order they are declared in the struct, and stops at the first error.
// Set the inputs that a parser reads, such as Target.RawReference, before
// calling it.
//
// The order decides which error is reported when several inputs are invalid,
// and which side effects have happened by then: cp reports an invalid
// --platform before an invalid reference because it declares Platforms before
// BinaryTarget, and Remote may read a secret from stdin.
//
// Options must not rely on another field having been parsed first. If one needs
// the result of another, it should contain it and call its Parse, as
// AnnotationUpdate does with Annotation. A step that combines separate options,
// such as Terminal.DisableTTY with Common.Debug, belongs in the command's
// PreRunE.
func Parse(cmd *cobra.Command, optsPtr any) error {
	for parser := range fields[FlagParser](optsPtr) {
		if err := parser.Parse(cmd); err != nil {
			// Reading user input (a secret from stdin, an annotation file) can
			// fail for reasons that are not command usage errors; keep their
			// ordinary exit code. Everything else is flag validation.
			if isInputError(err) {
				return err
			}
			return oerrors.Usage(err)
		}
	}
	return nil
}

// inputReadError marks an error from reading user input or an input file, so
// [Parse] does not report it as a usage error.
type inputReadError struct {
	err error
}

func (e *inputReadError) Error() string { return e.err.Error() }

func (e *inputReadError) Unwrap() error { return e.err }

// isInputError reports whether err came from reading user input or an input
// file rather than from validating flags.
func isInputError(err error) bool {
	var readErr *inputReadError
	if errors.As(err, &readErr) {
		return true
	}
	var pathErr *fs.PathError
	return errors.As(err, &pathErr)
}

// fields returns an iterator that yields all fields of the given struct that
// implement the given interface, in declaration order. Unexported and nested
// fields are not visited, so an option that contains several options has to
// call them itself, as BinaryTarget does.
func fields[T any](ptr any) iter.Seq[T] {
	return func(yield func(T) bool) {
		v := reflect.ValueOf(ptr).Elem()
		for i := range v.NumField() {
			f := v.Field(i)
			if f.CanSet() {
				if opts, ok := f.Addr().Interface().(T); ok {
					if !yield(opts) {
						return
					}
				}
			}
		}
	}
}
