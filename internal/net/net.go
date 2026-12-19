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

package net

import (
	"context"
	"net"
	"strconv"
	"strings"
)

// DialFunc is the function type for http.DialContext.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Dialer struct provides dialing function with predefined DNS resolves.
type Dialer struct {
	BaseDialContext DialFunc
	resolve         map[string]string
}

// Add adds an entry for DNS resolve. Host names are case-insensitive and IPv6
// literals are canonicalized, so from matches the dialed host regardless of
// case, enclosing brackets, or IPv6 formatting.
func (d *Dialer) Add(from string, fromPort int, to net.IP, toPort int) {
	if d.resolve == nil {
		d.resolve = make(map[string]string)
	}
	d.resolve[net.JoinHostPort(normalizeHost(from), strconv.Itoa(fromPort))] = net.JoinHostPort(to.String(), strconv.Itoa(toPort))
}

// DialContext connects to the addr on the named network using the provided
// context.
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if resolved, ok := d.resolve[normalizeAddr(addr)]; ok {
		addr = resolved
	}
	return d.BaseDialContext(ctx, network, addr)
}

func normalizeHost(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return strings.ToLower(host)
}

func normalizeAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return strings.ToLower(addr)
	}
	return net.JoinHostPort(normalizeHost(host), port)
}
