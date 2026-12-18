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
	var buf bytes.Buffer

	timestamp := entry.Time.Format(time.RFC3339Nano)
	levelText := strings.ToUpper(entry.Level.String())
	fmt.Fprintf(&buf, "[%s][%s]: %s\n", timestamp, levelText, entry.Message)
	// print data fields in sorted order so debug output is stable
	if len(entry.Data) > 0 {
		buf.WriteString("[Data]:\n")
		keys := make([]string, 0, len(entry.Data))
		for k := range entry.Data {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&buf, "  %s=%v\n", k, entry.Data[k])
		}
	}

	buf.WriteString(logEntrySeparator)
	return buf.Bytes(), nil
}
