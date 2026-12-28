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
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// TextFormatter formats logs into text.
type TextFormatter struct{}

// logEntrySeparator is the separator between log entries.
const logEntrySeparator = "\n\n" // two empty lines

// Format renders a single log entry.
func (f *TextFormatter) Format(entry *logrus.Entry) ([]byte, error) {
	return formatEntry(entry.Time, strings.ToUpper(entry.Level.String()), entry.Message, entry.Data), nil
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
