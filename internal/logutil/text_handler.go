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
package logutil

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// logEntrySeparator is the separator between log entries.
const logEntrySeparator = "\n\n" // two empty lines

// textHandler is a slog.Handler that writes records in the text format of the
// CLI logs.
type textHandler struct {
	mu     *sync.Mutex // shared by the handlers that write to out
	out    io.Writer
	level  slog.Leveler
	fields map[string]any
	prefix string
}

// NewTextHandler returns a slog.Handler that writes records at level or above
// to out in the text format of the CLI logs. Attributes in groups are written
// with the group names as a dotted prefix.
func NewTextHandler(out io.Writer, level slog.Leveler) slog.Handler {
	return &textHandler{mu: &sync.Mutex{}, out: out, level: level}
}

// Enabled reports whether the handler writes records at level.
func (h *textHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level.Level()
}

// Handle writes the record with a single call to Write.
func (h *textHandler) Handle(_ context.Context, record slog.Record) error {
	fields := make(map[string]any, len(h.fields)+record.NumAttrs())
	maps.Copy(fields, h.fields)
	record.Attrs(func(attr slog.Attr) bool {
		addField(fields, h.prefix, attr)
		return true
	})
	entry := formatEntry(record.Time, levelText(record.Level), record.Message, fields)

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.out.Write(entry)
	return err
}

// WithAttrs returns a handler that writes attrs with every record.
func (h *textHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.fields = make(map[string]any, len(h.fields)+len(attrs))
	maps.Copy(next.fields, h.fields)
	for _, attr := range attrs {
		addField(next.fields, h.prefix, attr)
	}
	return &next
}

// WithGroup returns a handler that prefixes subsequent field keys with name.
func (h *textHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := *h
	next.prefix += name + "."
	return &next
}

// levelText returns the name of the level in the logs. A level between two
// named levels has the name of the lower one.
func levelText(level slog.Level) string {
	switch {
	case level >= slog.LevelError:
		return "ERROR"
	case level >= slog.LevelWarn:
		return "WARNING"
	case level >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// addField adds attr to fields, flattening groups into prefixed keys.
func addField(fields map[string]any, prefix string, attr slog.Attr) {
	value := attr.Value.Resolve()
	if value.Kind() == slog.KindGroup {
		if attr.Key != "" {
			prefix += attr.Key + "."
		}
		for _, a := range value.Group() {
			addField(fields, prefix, a)
		}
		return
	}
	if attr.Key == "" {
		return
	}
	fields[prefix+attr.Key] = value.Any()
}

// formatEntry renders a single log entry. A zero timestamp is left out.
func formatEntry(timestamp time.Time, level, message string, fields map[string]any) []byte {
	var buf bytes.Buffer
	if !timestamp.IsZero() {
		fmt.Fprintf(&buf, "[%s]", timestamp.Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&buf, "[%s]: %s\n", level, message)
	// print data fields in sorted order so debug output is stable
	if len(fields) > 0 {
		buf.WriteString("[Data]:\n")
		for _, k := range slices.Sorted(maps.Keys(fields)) {
			fmt.Fprintf(&buf, "  %s=%v\n", k, fields[k])
		}
	}

	buf.WriteString(logEntrySeparator)
	return buf.Bytes()
}
