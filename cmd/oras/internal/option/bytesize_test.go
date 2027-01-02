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
	"math"
	"strconv"
	"testing"
)

func TestByteSize_Set(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    ByteSize
		wantErr bool
	}{
		{name: "bytes", value: "8388608", want: 8 << 20},
		{name: "explicit bytes", value: "100B", want: 100},
		{name: "KiB", value: "512KiB", want: 512 << 10},
		{name: "MiB", value: "64MiB", want: 64 << 20},
		{name: "GiB", value: "1GiB", want: 1 << 30},
		{name: "TiB", value: "1TiB", want: 1 << 40},
		{name: "lower case", value: "64mib", want: 64 << 20},
		{name: "space before unit", value: "64 MiB", want: 64 << 20},
		{name: "surrounding space", value: " 16MiB ", want: 16 << 20},
		{name: "largest size", value: strconv.FormatInt(math.MaxInt64, 10), want: math.MaxInt64},
		{name: "empty", value: "", wantErr: true},
		{name: "unit only", value: "MiB", wantErr: true},
		{name: "zero", value: "0", wantErr: true},
		{name: "zero with unit", value: "0MiB", wantErr: true},
		{name: "negative", value: "-1MiB", wantErr: true},
		{name: "fraction", value: "1.5MiB", wantErr: true},
		{name: "decimal unit", value: "64MB", wantErr: true},
		{name: "unknown unit", value: "64 pages", wantErr: true},
		{name: "too many digits", value: "99999999999999999999", wantErr: true},
		{name: "overflows with unit", value: "9223372036854775807GiB", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got ByteSize
			err := got.Set(tt.value)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ByteSize.Set(%q) error = %v, wantErr %v", tt.value, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("ByteSize.Set(%q) = %d, want %d", tt.value, got, tt.want)
			}
			if tt.wantErr && got != 0 {
				t.Errorf("ByteSize.Set(%q) changed the value to %d on error", tt.value, got)
			}
		})
	}
}

func TestByteSize_String(t *testing.T) {
	tests := []struct {
		size ByteSize
		want string
	}{
		{0, "0"},
		{100, "100"},
		{1 << 10, "1KiB"},
		{(1 << 10) + 1, "1025"},
		{8 << 20, "8MiB"},
		{64 << 20, "64MiB"},
		{1 << 30, "1GiB"},
		{3 << 30, "3GiB"},
		{(1 << 20) + (512 << 10), "1536KiB"},
	}
	for _, tt := range tests {
		if got := tt.size.String(); got != tt.want {
			t.Errorf("ByteSize(%d).String() = %q, want %q", int64(tt.size), got, tt.want)
		}
	}
}

func TestByteSize_Type(t *testing.T) {
	var s ByteSize
	if got := s.Type(); got != "size" {
		t.Errorf("ByteSize.Type() = %q, want %q", got, "size")
	}
}

func TestParseByteSize(t *testing.T) {
	tests := []struct {
		value   string
		want    int64
		wantErr bool
	}{
		{value: "0", want: 0},
		{value: "0KiB", want: 0},
		{value: "10", want: 10},
		{value: "2GiB", want: 2 << 30},
		{value: "", wantErr: true},
		{value: "-1", wantErr: true},
		{value: "5XiB", wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseByteSize(tt.value)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d, error %v", tt.value, got, err, tt.want, tt.wantErr)
		}
	}
}
