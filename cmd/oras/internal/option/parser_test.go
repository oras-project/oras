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

package option_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"oras.land/oras/cmd/oras/internal/option"
)

type Test struct {
	CntPtr *int
}

func (t *Test) Parse(_ *cobra.Command) error {
	*t.CntPtr++
	if *t.CntPtr == 2 {
		return errors.New("should not be tried twice")
	}
	return nil
}

func TestParse_once(t *testing.T) {
	cnt := 0
	type args struct {
		Test
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{"parse should be called once", args{Test{CntPtr: &cnt}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := option.Parse(nil, &tt.args); (err != nil) != tt.wantErr {
				t.Errorf("Parse() error = %v, wantErr %v", err, tt.wantErr)
			}

			if cnt != 1 {
				t.Errorf("Expect Parse() to be called once but got %v", cnt)
			}
		})
	}
}

func TestParse_err(t *testing.T) {
	cnt := 0
	type args struct {
		Test1 Test
		Test2 Test
		Test3 Test
		Test4 Test
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{"parse should be called twice and aborted with error", args{Test{CntPtr: &cnt}, Test{CntPtr: &cnt}, Test{CntPtr: &cnt}, Test{CntPtr: &cnt}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := option.Parse(nil, &tt.args); (err != nil) != tt.wantErr {
				t.Errorf("Parse() error = %v, wantErr %v", err, tt.wantErr)
			}

			if cnt != 2 {
				t.Errorf("Expect Parse() to be called twice but got %v", cnt)
			}
		})
	}
}

type orderedOption struct {
	name  string
	calls *[]string
}

func (o *orderedOption) Parse(_ *cobra.Command) error {
	*o.calls = append(*o.calls, "parse "+o.name)
	return nil
}

func (o *orderedOption) ApplyFlags(_ *pflag.FlagSet) {
	*o.calls = append(*o.calls, "apply "+o.name)
}

func TestParse_ApplyFlags_declarationOrder(t *testing.T) {
	var calls []string
	opts := struct {
		// not in alphabetical order, so that sorting by name would fail
		C orderedOption
		A orderedOption
		B orderedOption
	}{
		C: orderedOption{"C", &calls},
		A: orderedOption{"A", &calls},
		B: orderedOption{"B", &calls},
	}

	option.ApplyFlags(&opts, pflag.NewFlagSet("test", pflag.ContinueOnError))
	if err := option.Parse(nil, &opts); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := []string{
		"apply C", "apply A", "apply B",
		"parse C", "parse A", "parse B",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
}
