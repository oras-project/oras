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
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/slogtest"
	"time"

	"github.com/sirupsen/logrus"
)

func TestTextHandler_format(t *testing.T) {
	timestamp := time.Date(2024, time.December, 1, 23, 30, 1, 55, time.UTC)
	tests := []struct {
		name  string
		level slog.Level
		msg   string
		attrs []slog.Attr
		want  string
	}{
		{
			name:  "debug",
			level: slog.LevelDebug,
			msg:   "test debug",
			want:  "[2024-12-01T23:30:01.000000055Z][DEBUG]: test debug\n\n\n",
		},
		{
			name:  "info",
			level: slog.LevelInfo,
			msg:   "test info",
			want:  "[2024-12-01T23:30:01.000000055Z][INFO]: test info\n\n\n",
		},
		{
			name:  "warning with a field",
			level: slog.LevelWarn,
			msg:   "test warning",
			attrs: []slog.Attr{slog.String("testkey", "testval")},
			want:  "[2024-12-01T23:30:01.000000055Z][WARNING]: test warning\n[Data]:\n  testkey=testval\n\n\n",
		},
		{
			name:  "error with an error field",
			level: slog.LevelError,
			msg:   "test error",
			attrs: []slog.Attr{slog.Any("error", errors.New("failed"))},
			want:  "[2024-12-01T23:30:01.000000055Z][ERROR]: test error\n[Data]:\n  error=failed\n\n\n",
		},
		{
			name:  "level between info and warning",
			level: slog.LevelInfo + 1,
			msg:   "test level",
			want:  "[2024-12-01T23:30:01.000000055Z][INFO]: test level\n\n\n",
		},
		{
			name:  "fields are sorted",
			level: slog.LevelDebug,
			msg:   "GET",
			attrs: []slog.Attr{
				slog.String("url", "https://example.com/v2/"),
				slog.Uint64("id", 0),
				slog.String("header", `   "Foo": "*****"`),
			},
			want: "[2024-12-01T23:30:01.000000055Z][DEBUG]: GET\n[Data]:\n  header=   \"Foo\": \"*****\"\n  id=0\n  url=https://example.com/v2/\n\n\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			record := slog.NewRecord(timestamp, tt.level, tt.msg, 0)
			record.AddAttrs(tt.attrs...)
			if err := NewTextHandler(&buf, slog.LevelDebug).Handle(context.Background(), record); err != nil {
				t.Fatalf("Handle() error = %v", err)
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTextHandler_level(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewTextHandler(&buf, slog.LevelWarn))
	logger.Debug("debug message")
	logger.Info("info message")
	if buf.Len() != 0 {
		t.Errorf("output = %q, want nothing below the warning level", buf.String())
	}
	logger.Warn("warning message")
	logger.Error("error message")
	for _, want := range []string{"[WARNING]: warning message\n", "[ERROR]: error message\n"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output = %q, want it to contain %q", buf.String(), want)
		}
	}
}

// TestTextHandler_slogtest checks the rules that the slog documentation sets
// for handlers.
func TestTextHandler_slogtest(t *testing.T) {
	var buf bytes.Buffer
	slogtest.Run(t, func(*testing.T) slog.Handler {
		buf.Reset()
		return NewTextHandler(&buf, slog.LevelInfo)
	}, func(t *testing.T) map[string]any {
		t.Helper()
		return parseEntry(t, buf.String())
	})
}

// parseEntry parses a log entry whose message and values have no line breaks.
func parseEntry(t *testing.T, entry string) map[string]any {
	t.Helper()
	header, data, _ := strings.Cut(strings.TrimRight(entry, "\n"), "\n[Data]:\n")
	match := regexp.MustCompile(`^(?:\[([^]]+)\])?\[([A-Z]+)\]: (.*)$`).FindStringSubmatch(header)
	if match == nil {
		t.Fatalf("unexpected log entry %q", entry)
	}
	result := map[string]any{slog.LevelKey: match[2], slog.MessageKey: match[3]}
	if match[1] != "" {
		result[slog.TimeKey] = match[1]
	}
	for line := range strings.Lines(data) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		group := result
		names := strings.Split(key, ".")
		for _, name := range names[:len(names)-1] {
			if group[name] == nil {
				group[name] = map[string]any{}
			}
			group = group[name].(map[string]any)
		}
		group[names[len(names)-1]] = value
	}
	return result
}

// TestTextHandler_matchesLogrus checks that moving a log from logrus to the
// handler does not change the output.
func TestTextHandler_matchesLogrus(t *testing.T) {
	var fromLogrus, fromHandler bytes.Buffer
	logger := logrus.New()
	logger.SetFormatter(&TextFormatter{})
	logger.SetLevel(logrus.DebugLevel)
	logger.SetOutput(&fromLogrus)

	for _, l := range []*slog.Logger{NewSlogLogger(logger), slog.New(NewTextHandler(&fromHandler, slog.LevelDebug))} {
		l.Debug("Response", "id", uint64(1), "status", "200 OK", "header", "   \"A\": \"b\"\n   \"C\": \"d\"", "body", `{"key":"value"}`)
		l.Info("no fields")
		l.Error("failed", "error", errors.New("connection reset"), "nil", nil)
		l = l.With("with", 1).WithGroup("group").With("inner", true)
		l.Warn("line one\nline two", "registry", "localhost:5000", slog.Group("sub", "key", time.Second))
	}

	timestamps := regexp.MustCompile(`(?m)^\[\d{4}-[^]]+\]`)
	want := timestamps.ReplaceAllString(fromLogrus.String(), "[time]")
	if got := timestamps.ReplaceAllString(fromHandler.String(), "[time]"); got != want {
		t.Errorf("output = %s\nwant %s", got, want)
	}
	if n := strings.Count(want, "[time]"); n != 4 {
		t.Errorf("got %d entries, want 4", n)
	}
}

func TestTextHandler_derivedHandlersAreIndependent(t *testing.T) {
	var buf bytes.Buffer
	base := slog.New(NewTextHandler(&buf, slog.LevelInfo)).With("base", 1)
	first, second := base.With("first", 1), base.With("second", 2)

	for _, tt := range []struct {
		logger *slog.Logger
		want   string
	}{
		{first, "[Data]:\n  base=1\n  first=1\n\n\n"},
		{second, "[Data]:\n  base=1\n  second=2\n\n\n"},
		{base, "[Data]:\n  base=1\n\n\n"},
	} {
		buf.Reset()
		tt.logger.Info("message")
		if got := buf.String(); !strings.HasSuffix(got, tt.want) {
			t.Errorf("output = %q, want suffix %q", got, tt.want)
		}
	}
}

func TestTextHandler_concurrent(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewTextHandler(&buf, slog.LevelInfo))
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() { logger.With("worker", i).Info("message") })
	}
	wg.Wait()
	entries := strings.Split(strings.TrimSuffix(buf.String(), logEntrySeparator), logEntrySeparator)
	if len(entries) != 20 {
		t.Errorf("got %d entries, want 20", len(entries))
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestTextHandler_writeError(t *testing.T) {
	want := errors.New("write failed")
	record := slog.NewRecord(time.Now(), slog.LevelError, "message", 0)
	if err := NewTextHandler(failingWriter{want}, slog.LevelInfo).Handle(context.Background(), record); !errors.Is(err, want) {
		t.Errorf("Handle() error = %v, want %v", err, want)
	}
}
