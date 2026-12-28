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
	"errors"
	"fmt"
	"net"
	"reflect"
	"testing"
)

func TestRemote_parseResolve_ipv4(t *testing.T) {
	host := "mockedHost"
	hostPort := 443
	address := "192.168.1.1"
	addressPort := 12345
	var d Dialer
	d.Add(host, hostPort, net.ParseIP(address), addressPort)

	if len(d.resolve) != 1 {
		t.Fatalf("expect 1 resolve entries but got %v", d.resolve)
	}
	want := make(map[string]string)
	want["mockedhost:"+fmt.Sprint(hostPort)] = address + ":" + fmt.Sprint(addressPort)
	if !reflect.DeepEqual(want, d.resolve) {
		t.Fatalf("expecting %v  but got %v", want, d.resolve)
	}
}

func TestRemote_parseResolve_ipv6(t *testing.T) {
	var d Dialer
	d.Add("mockedHost", 443, net.ParseIP("::1"), 12345)

	want := map[string]string{"mockedhost:443": "[::1]:12345"}
	if !reflect.DeepEqual(want, d.resolve) {
		t.Fatalf("expecting %v  but got %v", want, d.resolve)
	}
}

func TestDialer_DialContext(t *testing.T) {
	tests := []struct {
		name string
		from string
		addr string
		want string
	}{
		{"same case", "registry.example.com", "registry.example.com:443", "192.168.1.1:5000"},
		{"upper-case rule", "Registry.Example.COM", "registry.example.com:443", "192.168.1.1:5000"},
		{"upper-case dialed host", "registry.example.com", "REGISTRY.example.com:443", "192.168.1.1:5000"},
		{"other host", "registry.example.com", "other.example.com:443", "other.example.com:443"},
		{"other port", "registry.example.com", "registry.example.com:80", "registry.example.com:80"},
		{"non-canonical IPv6 rule", "2001:db8:0:0::1", "[2001:db8::1]:443", "192.168.1.1:5000"},
		{"non-canonical dialed IPv6", "2001:db8::1", "[2001:0DB8::0001]:443", "192.168.1.1:5000"},
		{"expanded loopback IPv6", "0:0:0:0:0:0:0:1", "[::1]:443", "192.168.1.1:5000"},
		{"IPv4-mapped IPv6 dotted vs hex", "::ffff:127.0.0.1", "[::ffff:7f00:1]:443", "192.168.1.1:5000"},
		{"address without port", "registry.example.com", "registry.example.com", "registry.example.com"},
		{"trailing dot rule", "registry.example.com.", "registry.example.com:443", "192.168.1.1:5000"},
		{"trailing dot dialed host", "registry.example.com", "registry.example.com.:443", "192.168.1.1:5000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			errDialed := errors.New("dialed")
			d := Dialer{
				BaseDialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
					got = addr
					return nil, errDialed
				},
			}
			d.Add(tt.from, 443, net.ParseIP("192.168.1.1"), 5000)
			if _, err := d.DialContext(t.Context(), "tcp", tt.addr); !errors.Is(err, errDialed) {
				t.Fatalf("DialContext() error = %v, want %v", err, errDialed)
			}
			if got != tt.want {
				t.Errorf("dialed address = %q, want %q", got, tt.want)
			}
		})
	}
}
