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

package match

import (
	"fmt"
	"strings"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
)

// requestHeaderMatcher provides matching for request headers.
// Given a url prefix, it looks at the requests sent to the urls which
// match the given prefix, and check if these requests all contain
// the specified headers.
type requestHeaderMatcher struct {
	urlPrefix string
	headers   []string
}

// NewRequestHeaderMatcher returns a request header matcher
// with the given url prefix.
func NewRequestHeaderMatcher(urlPrefix string, headers []string) requestHeaderMatcher {
	return requestHeaderMatcher{urlPrefix, headers}
}

// Match matches got with wanted headers.
func (r requestHeaderMatcher) Match(got *gbytes.Buffer) {
	var missed []string

	raw := string(got.Contents())
	reqs := getRequestHeaders(getRequests(r.urlPrefix, raw))
	for _, req := range reqs {
		for _, h := range r.headers {
			if !strings.Contains(req, h) {
				missed = append(missed, h)
			}
		}
	}

	if len(missed) != 0 {
		fmt.Printf("Headers missed: %v\n", missed)
		ginkgo.Fail("failed to match all headers")
	}
}

// getRequests parses --debug output into the request records whose url
// contains urlPrefix. A request record is a debug entry with a url field
// and an HTTP method message. Response entries are skipped.
func getRequests(urlPrefix string, debugOutput string) []string {
	var reqs []string
	for _, entry := range strings.Split(debugOutput, "\n\n\n") {
		if !isRequestEntry(entry) {
			continue
		}
		if urlPrefix != "" && !strings.Contains(entry, urlPrefix) {
			continue
		}
		reqs = append(reqs, entry)
	}
	Expect(len(reqs) > 0).To(BeTrue(), "should output requests in debug logs")
	return reqs
}

// isRequestEntry reports whether entry is an HTTP request debug record.
// Response records use the message "Response" and also carry a url only on
// the request side.
func isRequestEntry(entry string) bool {
	if !strings.Contains(entry, "\n  url=") {
		return false
	}
	_, message, ok := strings.Cut(entry, "]: ")
	if !ok {
		return false
	}
	message, _, _ = strings.Cut(message, "\n")
	return message != "Response" && message != ""
}

// getRequestHeaders takes request records and returns each header field.
func getRequestHeaders(reqs []string) []string {
	headers := make([]string, len(reqs))
	for i, req := range reqs {
		_, header, ok := strings.Cut(req, "\n  header=")
		if !ok {
			continue
		}
		// header, id, and url are emitted in sorted field order.
		header, _, _ = strings.Cut(header, "\n  id=")
		headers[i] = header
	}
	return headers
}
