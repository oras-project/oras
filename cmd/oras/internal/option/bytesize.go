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
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/oras-project/oras-go/v3/registry/remote"
)

// ParseByteSize parses a non-negative integer with an optional unit suffix.
// An empty unit or B counts bytes. KiB, MiB, GiB, and TiB are powers of 1024.
func ParseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("size is empty")
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("size %q must be a non-negative integer with an optional unit (B, KiB, MiB, GiB, TiB)", s)
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("size %q is out of range", s)
	}
	unit := strings.TrimSpace(s[i:])
	mult, err := byteSizeMultiplier(unit)
	if err != nil {
		return 0, fmt.Errorf("size %q: %w", s, err)
	}
	if mult != 1 && n > math.MaxInt64/mult {
		return 0, fmt.Errorf("size %q is out of range", s)
	}
	return n * mult, nil
}

func byteSizeMultiplier(unit string) (int64, error) {
	switch strings.ToLower(unit) {
	case "", "b":
		return 1, nil
	case "kib":
		return 1 << 10, nil
	case "mib":
		return 1 << 20, nil
	case "gib":
		return 1 << 30, nil
	case "tib":
		return 1 << 40, nil
	default:
		return 0, fmt.Errorf("unknown unit %q (want B, KiB, MiB, GiB, or TiB)", unit)
	}
}

// ByteSize is a positive size in bytes that can be set from a flag, as a
// number of bytes or with a binary unit such as "64MiB". It implements
// [github.com/spf13/pflag.Value].
type ByteSize int64

// Set parses a size with [ParseByteSize]. The size must be greater than zero.
func (s *ByteSize) Set(value string) error {
	n, err := ParseByteSize(value)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("size %q must be greater than zero", strings.TrimSpace(value))
	}
	*s = ByteSize(n)
	return nil
}

// String returns the size with the largest binary unit that divides it.
func (s ByteSize) String() string {
	n := int64(s)
	for _, u := range []struct {
		name string
		size int64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if n >= u.size && n%u.size == 0 {
			return strconv.FormatInt(n/u.size, 10) + u.name
		}
	}
	return strconv.FormatInt(n, 10)
}

// Type returns the name of the value type shown in the flag usage.
func (s *ByteSize) Type() string {
	return "size"
}

// ChunkSizeRecommendation returns how to raise the chunk size if err reports
// that the registry requires larger chunks than the client allows.
func ChunkSizeRecommendation(err error) (string, bool) {
	var minLengthErr *remote.ChunkMinLengthError
	if !errors.As(err, &minLengthErr) {
		return "", false
	}
	size := ByteSize(minLengthErr.MinLength).String()
	return fmt.Sprintf("the registry requires chunks of at least %s; raise the chunk size with --chunk-size %s", size, size), true
}
