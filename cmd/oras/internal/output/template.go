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

package output

import (
	"io"
	"text/template"

	"github.com/Masterminds/sprig/v3"
)

// parseTemplate parses templateStr with the functions available to output
// templates.
func parseTemplate(templateStr string) (*template.Template, error) {
	return template.New("format output").Funcs(sprig.FuncMap()).Parse(templateStr)
}

// ValidateTemplate reports whether templateStr can be parsed as an output
// template, so that a malformed template is rejected before any work is done.
func ValidateTemplate(templateStr string) error {
	_, err := parseTemplate(templateStr)
	return err
}

// TemplateEncoder returns an Encoder that renders the object with templateStr.
func TemplateEncoder(templateStr string) Encoder {
	return func(out io.Writer, object any) error {
		return ParseAndWrite(out, object, templateStr)
	}
}

// ParseAndWrite renders the object to the writer with templateStr.
func ParseAndWrite(out io.Writer, object any, templateStr string) error {
	// parse template
	t, err := parseTemplate(templateStr)
	if err != nil {
		return err
	}
	// convert object to map[string]any
	converted, err := ToMap(object)
	if err != nil {
		return err
	}
	return t.Execute(out, converted)
}
