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
)

// ErrDuplicateKey is returned when an object in a JSON value has the same key
// more than once.
var ErrDuplicateKey = errors.New("duplicate key")

// CheckDuplicateKeys returns an error wrapping ErrDuplicateKey if any object
// in the JSON value data repeats a key. encoding/json keeps only the last
// value of a repeated key, so a repeated key would silently drop the earlier
// values.
func CheckDuplicateKeys(data []byte) error {
	return checkDuplicateKeys(json.NewDecoder(bytes.NewReader(data)), "")
}

// checkDuplicateKeys reads the next JSON value from decoder and returns an
// error wrapping ErrDuplicateKey if any object in it repeats a key. parent is
// the key that holds the value, or "" for the top-level value.
func checkDuplicateKeys(decoder *json.Decoder, parent string) error {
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
		seen := make(map[string]struct{})
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, _ := token.(string)
			if _, ok := seen[key]; ok {
				if parent == "" {
					return fmt.Errorf("%w %q", ErrDuplicateKey, key)
				}
				return fmt.Errorf("%w %q in %q", ErrDuplicateKey, key, parent)
			}
			seen[key] = struct{}{}
			if err := checkDuplicateKeys(decoder, key); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkDuplicateKeys(decoder, parent); err != nil {
				return err
			}
		}
	}
	// consume the closing delimiter
	_, err = decoder.Token()
	return err
}
