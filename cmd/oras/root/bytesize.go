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

package root

import "oras.land/oras/cmd/oras/internal/option"

// parseByteSize parses a non-negative integer with an optional unit suffix.
// An empty unit or B counts bytes. KiB, MiB, GiB, and TiB are powers of 1024.
func parseByteSize(s string) (int64, error) {
	return option.ParseByteSize(s)
}
