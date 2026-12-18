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
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/sirupsen/logrus"
	"oras.land/oras/internal/logutil"
)

// debugTransport wraps base with the oras-go LoggingTransport and the CLI
// debug logger, as ClientBuilder does for --debug.
func debugTransport(base http.RoundTripper, logger logrus.FieldLogger, sensitiveHeaders []string) http.RoundTripper {
	logging := remote.NewLoggingTransport(base, debugSlogLogger(logger))
	logging.SensitiveHeaders = sensitiveHeaders
	return logging
}

func TestDebugTransport_RedactsRedirectQueryValues(t *testing.T) {
	const secret = "private-query-credential"
	received := make(chan string, 1)
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer final.Close()

	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.Query().Get("X-Amz-Signature")
		http.Redirect(w, r, final.URL, http.StatusFound)
	}))
	defer sink.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/blob?X-Amz-Credential=example&X-Amz-Signature="+secret, http.StatusFound)
	}))
	defer redirector.Close()

	log := &bytes.Buffer{}
	logger := logrus.New()
	logger.SetLevel(logrus.DebugLevel)
	logger.SetOutput(log)
	logger.SetFormatter(&logutil.TextFormatter{})

	client := &http.Client{Transport: debugTransport(http.DefaultTransport, logger, nil)}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, redirector.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if got := <-received; got != secret {
		t.Fatalf("redirect query changed in transit: got %q, want %q", got, secret)
	}

	got := log.String()
	if strings.Contains(got, secret) || strings.Contains(got, "X-Amz-Signature") {
		t.Fatalf("debug log kept redirected URL query: %s", got)
	}
	if strings.Contains(got, "REDACTED") {
		t.Fatalf("debug log used a REDACTED placeholder: %s", got)
	}
}

func TestDebugTransport_RedactsCredentialResponseBody(t *testing.T) {
	const secret = "oversized-json-token"
	body := []byte(`{"access\u005ftoken":"` + secret + `","pad":"` + strings.Repeat("x", 16*1024) + `"}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	log := &bytes.Buffer{}
	logger := logrus.New()
	logger.SetLevel(logrus.DebugLevel)
	logger.SetOutput(log)
	logger.SetFormatter(&logutil.TextFormatter{})

	client := &http.Client{Transport: debugTransport(http.DefaultTransport, logger, []string{"X-API-Key"})}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", "api-key-secret")
	req.Header.Set("Authorization", "authorization-secret")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, body) {
		t.Fatal("debug transport did not leave the response body intact")
	}

	got := log.String()
	for _, leaked := range []string{secret, "api-key-secret", "authorization-secret"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("debug log contains %q:\n%s", leaked, got)
		}
	}
	if !strings.Contains(got, "*****") {
		t.Fatalf("debug log did not scrub sensitive headers: %s", got)
	}
}
