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
// Package logtest provides a logger for tests that records what is logged.
package logtest

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
)

// Entry is a recorded log entry.
type Entry struct {
	Level   slog.Level
	Message string
	// Data has the attributes of the entry. Groups are not supported.
	Data map[string]any
}

// Hook holds the entries of a logger created by NewLogger. It is safe for
// concurrent use.
type Hook struct {
	mu      sync.Mutex
	entries []Entry
}

// NewLogger returns a logger that writes nothing, and a hook that records its
// entries at level or above.
func NewLogger(level slog.Level) (*slog.Logger, *Hook) {
	hook := &Hook{}
	return slog.New(&handler{hook: hook, level: level}), hook
}

// AllEntries returns the recorded entries in the order they were logged.
func (h *Hook) AllEntries() []Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.entries)
}

// LastEntry returns the last recorded entry, or nil if there is none.
func (h *Hook) LastEntry() *Entry {
	entries := h.AllEntries()
	if len(entries) == 0 {
		return nil
	}
	return &entries[len(entries)-1]
}

type handler struct {
	hook  *Hook
	level slog.Level
	data  map[string]any
}

func (h *handler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *handler) Handle(_ context.Context, record slog.Record) error {
	entry := Entry{Level: record.Level, Message: record.Message, Data: map[string]any{}}
	maps.Copy(entry.Data, h.data)
	record.Attrs(func(attr slog.Attr) bool {
		entry.Data[attr.Key] = attr.Value.Resolve().Any()
		return true
	})
	h.hook.mu.Lock()
	defer h.hook.mu.Unlock()
	h.hook.entries = append(h.hook.entries, entry)
	return nil
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.data = map[string]any{}
	maps.Copy(next.data, h.data)
	for _, attr := range attrs {
		next.data[attr.Key] = attr.Value.Resolve().Any()
	}
	return &next
}

func (h *handler) WithGroup(string) slog.Handler {
	panic("logtest: groups are not supported")
}
