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
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/sirupsen/logrus"
	"oras.land/oras/internal/logutil"
)

// debugSlogLogger forwards debug records to the CLI logrus logger.
// Response bodies are checked again for credential fields, including JSON
// unicode escapes, so a truncated body cannot print a secret that oras-go's
// containsCredentialFields missed.
// Tracking issue: https://github.com/oras-project/oras-go/issues/1846
func debugSlogLogger(logger logrus.FieldLogger) *slog.Logger {
	return slog.New(&credentialBodyHandler{next: logutil.NewSlogLogger(logger).Handler()})
}

const redactedResponseBody = "   Response body redacted (potential credentials)"

// credentialJSONKeys are object keys the CLI refuses to print. This includes
// the keys internal/trace scanned and the extra keys oras-go scans.
var credentialJSONKeys = []string{
	"token",
	"access_token",
	"refresh_token",
	"id_token",
	"identity_token",
	"client_secret",
	"password",
	"secret",
}

var jsonUnicodeEscape = regexp.MustCompile(`\\u[0-9a-fA-F]{4}`)

type credentialBodyHandler struct {
	next slog.Handler
}

func (h *credentialBodyHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *credentialBodyHandler) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, rec.Message, rec.PC)
	rec.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "body" {
			if body, ok := attr.Value.Any().(string); ok && bodyHasCredential(body) {
				attr.Value = slog.StringValue(redactedResponseBody)
			}
		}
		out.AddAttrs(attr)
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *credentialBodyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &credentialBodyHandler{next: h.next.WithAttrs(attrs)}
}

func (h *credentialBodyHandler) WithGroup(name string) slog.Handler {
	return &credentialBodyHandler{next: h.next.WithGroup(name)}
}

// bodyHasCredential reports whether body contains a credential object key.
// JSON \u escapes are decoded first so a truncated body still matches.
func bodyHasCredential(body string) bool {
	decoded := jsonUnicodeEscape.ReplaceAllStringFunc(body, func(match string) string {
		r, err := strconv.ParseUint(match[2:], 16, 16)
		if err != nil || r > unicode.MaxRune {
			return match
		}
		return string(rune(r))
	})
	lower := strings.ToLower(decoded)
	for _, key := range credentialJSONKeys {
		if strings.Contains(lower, `"`+key+`"`) {
			return true
		}
	}
	return false
}
