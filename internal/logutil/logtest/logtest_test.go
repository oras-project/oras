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
// Package logutil provides the logger of the CLI.
package logtest

import (
	"log/slog"
	"reflect"
	"testing"
)

func TestNewLogger(t *testing.T) {
	logger, hook := NewLogger(slog.LevelInfo)
	if entry := hook.LastEntry(); entry != nil {
		t.Errorf("LastEntry() = %v, want nil before anything is logged", entry)
	}
	logger.Debug("dropped")
	logger.Info("first")
	logger.With("with", "a").Warn("second", "key", "b")

	want := []Entry{
		{Level: slog.LevelInfo, Message: "first", Data: map[string]any{}},
		{Level: slog.LevelWarn, Message: "second", Data: map[string]any{"with": "a", "key": "b"}},
	}
	if got := hook.AllEntries(); !reflect.DeepEqual(got, want) {
		t.Errorf("AllEntries() = %v, want %v", got, want)
	}
	if got := hook.LastEntry(); got == nil || !reflect.DeepEqual(*got, want[1]) {
		t.Errorf("LastEntry() = %v, want %v", got, want[1])
	}
}
