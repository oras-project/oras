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
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"oras.land/oras/internal/logutil"
)

func TestCredentialBodyHandler(t *testing.T) {
	const secret = "body-secret"
	tests := []struct {
		name     string
		body     string
		redacted bool
	}{
		{name: "token", body: `{"token":"` + secret + `"}`, redacted: true},
		{name: "key not covered by oras-go", body: `{"identity_token":"` + secret + `"}`, redacted: true},
		{name: "escaped key", body: `{"access\u005ftoken":"` + secret + `"}`, redacted: true},
		{name: "upper case key", body: `{"PASSWORD":"` + secret + `"}`, redacted: true},
		{name: "truncated body", body: `{"refresh_token":"` + secret, redacted: true},
		{name: "no credential", body: `{"name":"test"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			logger := slog.New(&credentialBodyHandler{next: logutil.NewTextHandler(&log, slog.LevelDebug)})
			logger.With("id", 1).Debug("Response", "status", "200 OK", "body", tt.body)

			want := "  body=" + tt.body + "\n"
			if tt.redacted {
				want = "  body=" + redactedResponseBody + "\n"
			}
			got := log.String()
			for _, text := range []string{"[DEBUG]: Response\n", "  id=1\n", "  status=200 OK\n", want} {
				if !strings.Contains(got, text) {
					t.Errorf("log = %q, want it to contain %q", got, text)
				}
			}
			if strings.Contains(got, secret) {
				t.Errorf("log contains the secret: %q", got)
			}
		})
	}
}
