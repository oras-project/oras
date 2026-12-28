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

// Package jsonutil provides helpers for JSON files given by the user.
package jsonutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrDuplicateKey is returned when an object in a JSON value has the same key
// more than once.
var ErrDuplicateKey = errors.New("duplicate key")

// TrimBOM returns data without a leading UTF-8 byte order mark. encoding/json
// rejects the mark, but editors and shells on Windows may write one, e.g.
// "Out-File -Encoding utf8" in Windows PowerShell.
func TrimBOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte("\ufeff"))
}

// CheckDuplicateKeys returns an error wrapping ErrDuplicateKey if any object
// in the JSON value data repeats a key. encoding/json keeps only the last
// value of a repeated key, so a repeated key would silently drop the earlier
// values. Keys are compared case-sensitively, as encoding/json does for maps.
func CheckDuplicateKeys(data []byte) error {
	return checkDuplicateKeys(json.NewDecoder(bytes.NewReader(data)), "", func(string) bool { return false })
}

// CheckDuplicateFields is like CheckDuplicateKeys for data that is decoded
// into a struct. encoding/json matches keys to struct fields
// case-insensitively, so keys that differ only in case are duplicates too.
// mapFields names the fields that hold a map, whose keys are compared
// case-sensitively.
func CheckDuplicateFields(data []byte, mapFields ...string) error {
	return checkDuplicateKeys(json.NewDecoder(bytes.NewReader(data)), "", func(parent string) bool {
		return !slices.ContainsFunc(mapFields, func(field string) bool {
			return strings.EqualFold(field, parent)
		})
	})
}

// checkDuplicateKeys reads the next JSON value from decoder and returns an
// error wrapping ErrDuplicateKey if any object in it repeats a key. parent is
// the key that holds the value, or "" for the top-level value. ignoreCase
// reports whether the keys of an object held by parent are compared
// case-insensitively.
func checkDuplicateKeys(decoder *json.Decoder, parent string, ignoreCase func(parent string) bool) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		fold := ignoreCase(parent)
		seen := make(map[string]struct{})
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, _ := token.(string)
			if _, ok := seen[key]; ok {
				return duplicateKeyError(fmt.Sprintf("%q", key), parent)
			}
			if fold {
				for other := range seen {
					if strings.EqualFold(other, key) {
						return duplicateKeyError(fmt.Sprintf("%q (same as %q)", key, other), parent)
					}
				}
			}
			seen[key] = struct{}{}
			if err := checkDuplicateKeys(decoder, key, ignoreCase); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkDuplicateKeys(decoder, parent, ignoreCase); err != nil {
				return err
			}
		}
	}
	// consume the closing delimiter
	_, err = decoder.Token()
	return err
}

// duplicateKeyError returns an error wrapping ErrDuplicateKey for the key
// described by key in the object held by parent.
func duplicateKeyError(key, parent string) error {
	if parent == "" {
		return fmt.Errorf("%w %s", ErrDuplicateKey, key)
	}
	return fmt.Errorf("%w %s in %q", ErrDuplicateKey, key, parent)
}
