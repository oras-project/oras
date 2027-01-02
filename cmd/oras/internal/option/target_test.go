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
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/registryutil"
)

func TestTarget_Parse_oci_path(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{
			name: "reference without tag",
			raw:  "mocked/test",
		},
		{
			name: "valid tag",
			raw:  "mocked/test:latest",
		},
		{
			name: "reference with registry port",
			raw:  "localhost:5000/hello:v1",
		},
		{
			name: "uppercase reference",
			raw:  "MyRepo:v1",
		},
		{
			name:    "tag containing space passes parse",
			raw:     "mocked/test:BAD TAG",
			wantErr: false,
		},
		{
			name:    "tag containing invalid characters passes parse",
			raw:     "mocked/test:bad!tag",
			wantErr: false,
		},
		{
			name: "digest reference",
			raw:  "mocked/test@sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
		},
		{
			name:    "reference with @ in name passes parse",
			raw:     "mocked/test@not-a-digest",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Target{
				Path:         "foo",
				RawReference: tt.raw,
			}
			cmd := &cobra.Command{}
			ApplyFlags(&opts, cmd.Flags())

			err := opts.Parse(cmd)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Target.Parse() error = %v, wantErr %v", err, tt.wantErr)
			}

			if tt.wantErr {
				if !errors.Is(err, errdef.ErrInvalidReference) {
					t.Errorf("Target.Parse() error = %v, want %v", err, errdef.ErrInvalidReference)
				}
				return
			}

			if opts.Type != TargetTypeOCILayout {
				t.Errorf("Target.Parse() got type %q, want %q", opts.Type, TargetTypeOCILayout)
			}
			if opts.Reference != tt.raw {
				t.Errorf("Target.Parse() got reference %q, want %q", opts.Reference, tt.raw)
			}
		})
	}
}

func TestTarget_Parse_oci(t *testing.T) {
	opts := Target{IsOCILayout: true}
	cmd := &cobra.Command{}
	ApplyFlags(&opts, cmd.Flags())
	err := opts.Parse(cmd)
	if !errors.Is(err, errdef.ErrInvalidReference) {
		t.Errorf("Target.Parse() error = %v, expect %v", err, errdef.ErrInvalidReference)
	}
	if opts.Type != TargetTypeOCILayout {
		t.Errorf("Target.Parse() failed, got %q, want %q", opts.Type, TargetTypeOCILayout)
	}
}

func TestTarget_Parse_oci_and_oci_path(t *testing.T) {
	opts := Target{}
	cmd := &cobra.Command{}
	opts.ApplyFlags(cmd.Flags())
	cmd.SetArgs([]string{"--oci-layout", "foo", "--oci-layout-path", "foo"})
	if err := cmd.Execute(); err != nil {
		t.Errorf("cmd.Execute() error = %v", err)
	}
	err := opts.Parse(cmd)
	if err == nil {
		t.Errorf("expect Target.Parse() to fail but not")
	}
	if !strings.Contains(err.Error(), "cannot be used at the same time") {
		t.Errorf("expect error message to contain 'cannot be used at the same time' but not")
	}
}

func TestTarget_Parse_to_oci_and_oci_path(t *testing.T) {
	opts := Target{}
	cmd := &cobra.Command{}
	opts.setFlagDetails("to", "destination")
	opts.ApplyFlags(cmd.Flags())
	cmd.SetArgs([]string{"--to-oci-layout", "foo", "--to-oci-layout-path", "foo"})
	if err := cmd.Execute(); err != nil {
		t.Errorf("cmd.Execute() error = %v", err)
	}
	err := opts.Parse(cmd)
	if err == nil {
		t.Errorf("expect Target.Parse() to fail but not")
	}
	if !strings.Contains(err.Error(), "cannot be used at the same time") {
		t.Errorf("expect error message to contain 'cannot be used at the same time' but not")
	}
}

func TestTarget_Parse_oci_header_flags(t *testing.T) {
	tests := []struct {
		name   string
		prefix string
		args   []string
	}{
		{"oci layout", "", []string{"--oci-layout", "--header", "foo:bar"}},
		{"oci layout path", "", []string{"--oci-layout-path", "foo", "--header", "foo:bar"}},
		{"source oci layout path", "from", []string{"--from-oci-layout-path", "foo", "--from-header", "foo:bar"}},
		{"destination oci layout path", "to", []string{"--to-oci-layout-path", "foo", "--to-header", "foo:bar"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Target{RawReference: "mocked/test"}
			cmd := &cobra.Command{}
			opts.setFlagDetails(tt.prefix, "test")
			opts.ApplyFlags(cmd.Flags())
			cmd.SetArgs(tt.args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("cmd.Execute() error = %v", err)
			}
			err := opts.Parse(cmd)
			if err == nil || !strings.Contains(err.Error(), "custom header flags cannot be used on an OCI image layout target") {
				t.Errorf("Target.Parse() error = %v, want an error about custom header flags", err)
			}
		})
	}
}

func TestTarget_Parse_remote(t *testing.T) {
	opts := Target{
		RawReference: "mocked/test",
		IsOCILayout:  false,
	}
	cmd := &cobra.Command{}
	ApplyFlags(&opts, cmd.Flags())
	if err := opts.Parse(cmd); err != nil {
		t.Errorf("Target.Parse() error = %v", err)
	}
	if opts.Type != TargetTypeRemote {
		t.Errorf("Target.Parse() failed, got %q, want %q", opts.Type, TargetTypeRemote)
	}
}

func TestTarget_Parse_remote_err(t *testing.T) {
	opts := Target{
		RawReference: "/test",
		IsOCILayout:  false,
	}
	cmd := &cobra.Command{}
	ApplyFlags(&opts, cmd.Flags())
	if err := opts.Parse(cmd); err == nil {
		t.Errorf("expect Target.Parse() to fail but not")
	}
}

func Test_parseOCILayoutReference(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		want1   string
		wantErr bool
	}{
		{"Empty input", "", "", "", true},
		{"Empty path and tag", ":", "", "", true},
		{"Empty path and digest", "@", "", "", true},
		{"Empty path and valid digest", "@sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", "", "", true},
		{"Empty digest", "path@", "path", "", false},
		{"Empty tag", "path:", "path", "", false},
		{"path and digest", "path@digest", "path", "digest", false},
		{"path and tag", "path:tag", "path", "tag", false},
		{"Invalid tag with space", "path:BAD TAG", "path", "BAD TAG", false},
		{"Invalid tag with invalid character", "path:bad!tag", "path", "bad!tag", false},
		{"Valid OCI layout reference with build metadata", "path:1.0.0+build", "path", "1.0.0+build", false},
		{"path containing @ and tag", "dir@v1/path:tag", "dir@v1/path", "tag", false},
		{"path containing @ and no reference", "dir@v1/path", "dir@v1/path", "", false},
		{"path containing @ and digest", "dir@v1/path@digest", "dir@v1/path", "digest", false},
		{"path containing @ and tag on Windows", `dir@v1\path:tag`, `dir@v1\path`, "tag", false},
		{"tag containing @ and slash", "path:foo@bar/baz", "path", "foo@bar/baz", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Target{RawReference: tt.raw}
			err := opts.parseOCILayoutReference()

			if (err != nil) != tt.wantErr {
				t.Errorf("parseOCILayoutReference() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if tt.wantErr {
				if !errors.Is(err, errdef.ErrInvalidReference) {
					t.Errorf("parseOCILayoutReference() error = %v, want %v", err, errdef.ErrInvalidReference)
				}
				return
			}

			if opts.Path != tt.want {
				t.Errorf("parseOCILayoutReference() got = %v, want %v", opts.Path, tt.want)
			}
			if opts.Reference != tt.want1 {
				t.Errorf("parseOCILayoutReference() got1 = %v, want %v", opts.Reference, tt.want1)
			}
		})
	}
}

func TestTarget_ModifyError_ociLayout(t *testing.T) {
	errClient := errors.New("client error")
	opts := &Target{}
	cmd := &cobra.Command{}
	modified, got := opts.ModifyError(cmd, errClient)

	if modified {
		t.Errorf("expect error not to be modified but received true")
	}
	if !errors.Is(got, errClient) {
		t.Errorf("unexpected output from Target.ModifyError() = %v", got)
	}
	if want := "Error:"; cmd.ErrPrefix() != want {
		t.Errorf("unexpected error prefix set on command: %q, want %q", cmd.ErrPrefix(), want)
	}
}

func TestTarget_ModifyError_NotFound(t *testing.T) {
	// test errdef.ErrNotFound error returned by oci layout and remote
	tests := []struct {
		name            string
		targetType      string
		rawReference    string
		wantErrPrefix   string
		wantModifiedErr error
		wantModified    bool
		isOCILayout     bool
	}{
		{
			name:          "not found",
			targetType:    TargetTypeOCILayout,
			rawReference:  "oci-dir:latest",
			wantErrPrefix: "Error:",
			wantModified:  false,
			isOCILayout:   true,
		},
		{
			name:          "oci layout path not found",
			targetType:    TargetTypeOCILayout,
			rawReference:  "latest",
			wantErrPrefix: "Error:",
			wantModified:  false,
			isOCILayout:   false,
		},
		{
			name:          "remote not found",
			targetType:    TargetTypeRemote,
			rawReference:  "localhost:5000/test:latest",
			wantErrPrefix: oerrors.RegistryErrorPrefix,
			wantModified:  true,
			isOCILayout:   false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &Target{
				Type:         tt.targetType,
				RawReference: tt.rawReference,
				IsOCILayout:  tt.isOCILayout,
			}
			cmd := &cobra.Command{}
			originalErr := fmt.Errorf("not found: %w", errdef.ErrNotFound)
			modified, got := opts.ModifyError(cmd, originalErr)
			if modified != tt.wantModified {
				t.Errorf("Target.ModifyError() modified = %v, want %v", modified, tt.wantModified)
			}
			if !errors.Is(got, originalErr) {
				t.Errorf("Target.ModifyError() got = %v, want %v", got, originalErr)
			}
			if cmd.ErrPrefix() != tt.wantErrPrefix {
				t.Errorf("Target.ModifyError() cmd.ErrPrefix() = %q, want %q", cmd.ErrPrefix(), tt.wantErrPrefix)
			}
		})
	}
}

func TestTarget_ModifyError_errResponse(t *testing.T) {
	errResp := &errcode.ErrorResponse{
		URL:        &url.URL{Host: "localhost:5000"},
		StatusCode: http.StatusUnauthorized,
		Errors: errcode.Errors{
			errcode.Error{
				Code:    "NAME_INVALID",
				Message: "invalid name",
			},
		},
	}

	opts := &Target{
		Type:         TargetTypeRemote,
		RawReference: "localhost:5000/test:v1",
	}
	cmd := &cobra.Command{}
	modified, got := opts.ModifyError(cmd, errResp)

	if !modified {
		t.Errorf("expected error to be modified but received %v", modified)
	}
	if got.Error() != errResp.Errors.Error() {
		t.Errorf("unexpected output from Target.ModifyError() = %v", got)
	}
	if cmd.ErrPrefix() != oerrors.RegistryErrorPrefix {
		t.Errorf("unexpected error prefix set on command: %q, want %q", cmd.ErrPrefix(), oerrors.RegistryErrorPrefix)
	}
}

func TestTarget_ModifyError_errInvalidReference(t *testing.T) {
	errResp := &errcode.ErrorResponse{
		URL:        &url.URL{Host: "registry-1.docker.io"},
		StatusCode: http.StatusUnauthorized,
		Errors: errcode.Errors{
			errcode.Error{
				Code:    "000",
				Message: "mocked message",
				Detail:  map[string]string{"mocked key": "mocked value"},
			},
		},
	}
	opts := &Target{
		Type:         TargetTypeRemote,
		RawReference: "invalid-reference",
	}
	cmd := &cobra.Command{}
	modified, got := opts.ModifyError(cmd, errResp)

	if modified {
		t.Errorf("expect error not to be modified but received true")
	}
	if !errors.Is(got, errResp) {
		t.Errorf("unexpected output from Target.ModifyError() = %v", got)
	}
	if want := "Error:"; cmd.ErrPrefix() != want {
		t.Errorf("unexpected error prefix set on command: %q, want %q", cmd.ErrPrefix(), want)
	}
}

func TestTarget_ModifyError_errHostNotMatching(t *testing.T) {
	errResp := &errcode.ErrorResponse{
		URL:        &url.URL{Host: "registry-1.docker.io"},
		StatusCode: http.StatusUnauthorized,
		Errors: errcode.Errors{
			errcode.Error{
				Code:    "000",
				Message: "mocked message",
				Detail:  map[string]string{"mocked key": "mocked value"},
			},
		},
	}

	opts := &Target{
		Type:         TargetTypeRemote,
		RawReference: "registry-2.docker.io/test:tag",
	}
	cmd := &cobra.Command{}
	modified, _ := opts.ModifyError(cmd, errResp)
	if modified {
		t.Errorf("expect error not to be modified but received true")
	}
	if want := "Error:"; cmd.ErrPrefix() != want {
		t.Errorf("unexpected error prefix set on command: %q, want %q", cmd.ErrPrefix(), want)
	}
}

func TestTarget_ModifyError_dockerHint(t *testing.T) {
	type fields struct {
		Remote       Remote
		RawReference string
		Type         string
		Reference    string
		Path         string
		IsOCILayout  bool
	}
	errs := errcode.Errors{
		errcode.Error{
			Code:    "000",
			Message: "mocked message",
			Detail:  map[string]string{"mocked key": "mocked value"},
		},
	}
	tests := []struct {
		name        string
		fields      fields
		err         error
		modifiedErr *oerrors.Error
	}{
		{
			"namespace already exists",
			fields{
				Type:         TargetTypeRemote,
				RawReference: "docker.io/library/alpine:latest",
			},
			&errcode.ErrorResponse{
				URL:        &url.URL{Host: "registry-1.docker.io"},
				StatusCode: http.StatusUnauthorized,
				Errors:     errs,
			},
			&oerrors.Error{Err: errs},
		},
		{
			"no namespace",
			fields{
				Type:         TargetTypeRemote,
				RawReference: "docker.io",
			},
			&errcode.ErrorResponse{
				URL:        &url.URL{Host: "registry-1.docker.io"},
				StatusCode: http.StatusUnauthorized,
				Errors:     errs,
			},
			&oerrors.Error{Err: errs},
		},
		{
			"not 401",
			fields{
				Type:         TargetTypeRemote,
				RawReference: "docker.io",
			},
			&errcode.ErrorResponse{
				URL:        &url.URL{Host: "registry-1.docker.io"},
				StatusCode: http.StatusConflict,
				Errors:     errs,
			},
			&oerrors.Error{Err: errs},
		},
		{
			"should hint",
			fields{
				Type:         TargetTypeRemote,
				RawReference: "docker.io/alpine",
				Path:         "oras test",
			},
			&errcode.ErrorResponse{
				URL:        &url.URL{Host: "registry-1.docker.io"},
				StatusCode: http.StatusUnauthorized,
				Errors:     errs,
			},
			&oerrors.Error{
				Err:            errs,
				Recommendation: "Namespace seems missing. Do you mean ` docker.io/library/alpine`?",
			},
		},
	}

	cmd := &cobra.Command{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &Target{
				Remote:       tt.fields.Remote,
				RawReference: tt.fields.RawReference,
				Type:         tt.fields.Type,
				Reference:    tt.fields.Reference,
				Path:         tt.fields.Path,
				IsOCILayout:  tt.fields.IsOCILayout,
			}
			modified, got := opts.ModifyError(cmd, tt.err)
			var gotErr *oerrors.Error
			if !errors.As(got, &gotErr) {
				t.Errorf("expecting error to be *oerrors.Error but received %T", got)
			}
			if gotErr.Err.Error() != tt.modifiedErr.Err.Error() || gotErr.Usage != tt.modifiedErr.Usage || gotErr.Recommendation != tt.modifiedErr.Recommendation {
				t.Errorf("Target.ModifyError() error = %v, wantErr %v", gotErr, tt.modifiedErr)
			}
			if !modified {
				t.Errorf("Failed to modify %v", tt.err)
			}
		})
	}
}

func TestTarget_EnsureReferenceNotEmpty(t *testing.T) {
	tests := []struct {
		name      string
		reference string
		allowTag  bool
		wantErr   bool
	}{
		{
			name:      "reject tag when digest is required",
			reference: "test",
			allowTag:  false,
			wantErr:   true,
		},
		{
			name:      "accept digest when digest is required",
			reference: "sha256:" + strings.Repeat("a", 64),
			allowTag:  false,
			wantErr:   false,
		},
		{
			name:      "accept tag when tags are allowed",
			reference: "test",
			allowTag:  true,
			wantErr:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := Target{
				RawReference: "localhost:5000/repo:" + tt.reference,
				Reference:    tt.reference,
			}

			rootCmd := &cobra.Command{Use: "oras"}
			blobCmd := &cobra.Command{Use: "blob"}
			fetchCmd := &cobra.Command{Use: "fetch"}

			rootCmd.AddCommand(blobCmd)
			blobCmd.AddCommand(fetchCmd)

			err := target.EnsureReferenceNotEmpty(fetchCmd, tt.allowTag)
			if (err != nil) != tt.wantErr {
				t.Fatalf("EnsureReferenceNotEmpty() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && tt.wantErr && !strings.Contains(err.Error(), "no digest specified") {
				t.Errorf("EnsureReferenceNotEmpty() error = %v, want digest error", err)
			}
		})
	}
}

func TestTarget_NewTarget_remote(t *testing.T) {
	opts := Target{
		Remote:       Remote{plainHTTP: plainHTTPNotSpecified},
		Type:         TargetTypeRemote,
		RawReference: "localhost:5000/test:v1",
		Path:         "localhost:5000/test",
		Reference:    "v1",
	}
	got, err := opts.NewTarget(Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Target.NewTarget() error = %v", err)
	}
	repo, ok := got.(*remote.Repository)
	if !ok {
		t.Fatalf("Target.NewTarget() = %T, want *remote.Repository", got)
	}
	if want := "localhost:5000/test"; repo.Reference().String() != want {
		t.Errorf("Target.NewTarget() reference = %q, want %q", repo.Reference().String(), want)
	}
}

func TestTarget_NewDeleters_remote(t *testing.T) {
	opts := Target{
		Remote:       Remote{plainHTTP: plainHTTPNotSpecified},
		Type:         TargetTypeRemote,
		RawReference: "localhost:5000/test:v1",
		Path:         "localhost:5000/test",
		Reference:    "v1",
	}
	if _, err := opts.NewBlobDeleter(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("Target.NewBlobDeleter() error = %v", err)
	}
	if _, err := opts.NewManifestDeleter(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("Target.NewManifestDeleter() error = %v", err)
	}
}

func TestTarget_NewTarget_remote_invalidReference(t *testing.T) {
	opts := Target{
		Remote:       Remote{plainHTTP: plainHTTPNotSpecified},
		Type:         TargetTypeRemote,
		RawReference: "invalid reference",
		Path:         "invalid reference",
	}
	if _, err := opts.NewTarget(Common{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("Target.NewTarget() error = nil, want error")
	}
}

func TestTarget_NewReadonlyTarget_remote(t *testing.T) {
	opts := Target{
		Remote:       Remote{plainHTTP: plainHTTPNotSpecified},
		Type:         TargetTypeRemote,
		RawReference: "localhost:5000/test:v1",
		Path:         "localhost:5000/test",
		Reference:    "v1",
	}
	got, err := opts.NewReadonlyTarget(context.Background(), Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Target.NewReadonlyTarget() error = %v", err)
	}
	if _, ok := got.(*remote.Repository); !ok {
		t.Fatalf("Target.NewReadonlyTarget() = %T, want *remote.Repository", got)
	}
}

func TestTarget_Parse_remote_scheme(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:1/repo:tag",
		"https://localhost:5000/repo",
		"oci://localhost:5000/repo:tag",
	} {
		opts := Target{
			RawReference: raw,
			IsOCILayout:  false,
		}
		cmd := &cobra.Command{}
		ApplyFlags(&opts, cmd.Flags())
		if err := opts.Parse(cmd); err == nil {
			t.Errorf("expect Target.Parse(%q) to fail but not", raw)
		}
	}
}

func TestTarget_ModifyError_ociLayoutPathSkipsRemoteHandling(t *testing.T) {
	opts := &Target{
		Type:         TargetTypeOCILayout,
		Path:         t.TempDir(),
		RawReference: "latest",
		IsOCILayout:  false,
	}
	errs := []error{
		auth.ErrBasicCredentialNotFound,
		errdef.ErrNotFound,
		&errcode.ErrorResponse{
			URL:        &url.URL{Host: "localhost:5000"},
			StatusCode: http.StatusUnauthorized,
		},
	}
	for _, inputErr := range errs {
		cmd := &cobra.Command{}
		modified, got := opts.ModifyError(cmd, inputErr)
		if modified {
			t.Errorf("ModifyError(%T) modified = true, want false", inputErr)
		}
		if !errors.Is(got, inputErr) {
			t.Errorf("ModifyError(%T) = %v, want %v", inputErr, got, inputErr)
		}
		if gotPrefix, wantPrefix := cmd.ErrPrefix(), "Error:"; gotPrefix != wantPrefix {
			t.Errorf("ModifyError(%T) cmd.ErrPrefix() = %q, want %q", inputErr, gotPrefix, wantPrefix)
		}
	}
}

func TestTarget_unknownTypeErrors(t *testing.T) {
	opts := Target{Type: "unsupported"}
	if _, err := opts.NewTarget(Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "unknown target type") {
		t.Errorf("NewTarget() error = %v, want unknown target type error", err)
	}
	if _, err := opts.NewExistingTarget(Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "unknown target type") {
		t.Errorf("NewExistingTarget() error = %v, want unknown target type error", err)
	}
	if _, err := opts.NewBlobDeleter(Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "unknown target type") {
		t.Errorf("NewBlobDeleter() error = %v, want unknown target type error", err)
	}
	if _, err := opts.NewManifestDeleter(Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "unknown target type") {
		t.Errorf("NewManifestDeleter() error = %v, want unknown target type error", err)
	}
	if _, err := opts.NewReadonlyTarget(context.Background(), Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "unknown target type") {
		t.Errorf("NewReadonlyTarget() error = %v, want unknown target type error", err)
	}
}

func TestTarget_NewTarget_ociLayout(t *testing.T) {
	opts := Target{
		Type: TargetTypeOCILayout,
		Path: t.TempDir(),
	}
	if _, err := opts.NewTarget(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("NewTarget() error = %v", err)
	}
	if _, err := opts.NewBlobDeleter(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("NewBlobDeleter() error = %v", err)
	}
	if _, err := opts.NewManifestDeleter(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("NewManifestDeleter() error = %v", err)
	}
}

func TestTarget_NewExistingTarget(t *testing.T) {
	remoteOpts := Target{
		Remote:       Remote{plainHTTP: plainHTTPNotSpecified},
		Type:         TargetTypeRemote,
		RawReference: "localhost:5000/test:v1",
		Path:         "localhost:5000/test",
		Reference:    "v1",
	}
	got, err := remoteOpts.NewExistingTarget(Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewExistingTarget() error = %v", err)
	}
	if _, ok := got.(*remote.Repository); !ok {
		t.Errorf("NewExistingTarget() = %T, want *remote.Repository", got)
	}

	layoutPath := t.TempDir()
	layoutOpts := Target{Type: TargetTypeOCILayout, Path: layoutPath}
	if _, err := layoutOpts.NewTarget(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("NewTarget() error = %v", err)
	}
	if _, err := layoutOpts.NewExistingTarget(Common{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("NewExistingTarget() on an existing layout error = %v", err)
	}

	missingPath := filepath.Join(t.TempDir(), "missing")
	missingOpts := Target{Type: TargetTypeOCILayout, Path: missingPath}
	if _, err := missingOpts.NewExistingTarget(Common{}, slog.New(slog.DiscardHandler)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("NewExistingTarget() error = %v, want error wrapping fs.ErrNotExist", err)
	}
	if _, err := os.Stat(missingPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", missingPath, err)
	}

	nonLayoutPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonLayoutPath, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	nonLayoutOpts := Target{Type: TargetTypeOCILayout, Path: nonLayoutPath}
	if _, err := nonLayoutOpts.NewExistingTarget(Common{}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "not an OCI image layout") {
		t.Errorf("NewExistingTarget() error = %v, want invalid OCI layout error", err)
	}
	for _, name := range []string{"oci-layout", "index.json", "blobs"} {
		if _, err := os.Stat(filepath.Join(nonLayoutPath, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", name, err)
		}
	}
}

func TestTarget_NewDeleters_ociLayoutValidation(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing")
	nonLayoutPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonLayoutPath, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	markerDirPath := t.TempDir()
	if err := os.Mkdir(filepath.Join(markerDirPath, "oci-layout"), 0700); err != nil {
		t.Fatalf("os.Mkdir() error = %v", err)
	}
	layoutContent := []byte(`{"imageLayoutVersion":"1.0.0"}`)
	incompletePath := t.TempDir()
	if err := os.WriteFile(filepath.Join(incompletePath, "oci-layout"), layoutContent, 0600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	indexDirPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(indexDirPath, "oci-layout"), layoutContent, 0600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	if err := os.Mkdir(filepath.Join(indexDirPath, "index.json"), 0700); err != nil {
		t.Fatalf("os.Mkdir() error = %v", err)
	}

	tests := []struct {
		name         string
		path         string
		wantErr      error
		wantErrText  string
		checkMarkers bool
		wantLayout   bool
	}{
		{
			name:    "missing path",
			path:    missingPath,
			wantErr: fs.ErrNotExist,
		},
		{
			name:         "empty directory",
			path:         t.TempDir(),
			wantErrText:  "not an OCI image layout",
			checkMarkers: true,
		},
		{
			name:         "non-layout directory",
			path:         nonLayoutPath,
			wantErrText:  "not an OCI image layout",
			checkMarkers: true,
		},
		{
			name:        "oci-layout is a directory",
			path:        markerDirPath,
			wantErrText: "oci-layout is not a regular file",
		},
		{
			name:        "missing index.json",
			path:        incompletePath,
			wantErrText: "index.json file not found",
			wantLayout:  true,
		},
		{
			name:        "index.json is a directory",
			path:        indexDirPath,
			wantErrText: "index.json is not a regular file",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := Target{Type: TargetTypeOCILayout, Path: tt.path}
			for name, newDeleter := range map[string]func() (ResolvableDeleter, error){
				"blob": func() (ResolvableDeleter, error) { return opts.NewBlobDeleter(Common{}, slog.New(slog.DiscardHandler)) },
				"manifest": func() (ResolvableDeleter, error) {
					return opts.NewManifestDeleter(Common{}, slog.New(slog.DiscardHandler))
				},
			} {
				_, err := newDeleter()
				if tt.wantErr != nil {
					if !errors.Is(err, tt.wantErr) {
						t.Errorf("%s deleter error = %v, want error wrapping %v", name, err, tt.wantErr)
					}
				} else if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
					t.Errorf("%s deleter error = %v, want error containing %q", name, err, tt.wantErrText)
				}
			}
			if tt.path == missingPath {
				if _, err := os.Stat(missingPath); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", missingPath, err)
				}
				return
			}
			if tt.wantLayout {
				if got, err := os.ReadFile(filepath.Join(tt.path, "oci-layout")); err != nil {
					t.Errorf("os.ReadFile() error = %v", err)
				} else if !bytes.Equal(got, layoutContent) {
					t.Errorf("oci-layout changed: got %q, want %q", got, layoutContent)
				}
				for _, name := range []string{"index.json", "blobs"} {
					if _, err := os.Stat(filepath.Join(tt.path, name)); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", name, err)
					}
				}
				return
			}
			if !tt.checkMarkers {
				return
			}
			for _, marker := range []string{"oci-layout", "index.json"} {
				if _, err := os.Stat(filepath.Join(tt.path, marker)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", marker, err)
				}
			}
		})
	}
}

func TestTarget_ModifyError_keepsRecommendation(t *testing.T) {
	errResp := &errcode.ErrorResponse{
		URL:        &url.URL{Host: "registry.example"},
		StatusCode: http.StatusMethodNotAllowed,
	}
	opts := &Target{
		Type:         TargetTypeRemote,
		RawReference: "registry.example/test",
	}
	err := &oerrors.Error{
		Err:            fmt.Errorf("failed to stream stdin to destination: %w", errResp),
		Recommendation: "push from a file instead",
	}
	modified, got := opts.ModifyError(&cobra.Command{}, err)
	if !modified {
		t.Fatalf("Target.ModifyError() modified = false, want true")
	}
	var gotErr *oerrors.Error
	if !errors.As(got, &gotErr) {
		t.Fatalf("Target.ModifyError() error = %T, want *oerrors.Error", got)
	}
	if gotErr.Err.Error() != errResp.Error() {
		t.Errorf("Target.ModifyError() Err = %v, want %v", gotErr.Err, errResp)
	}
	if want := "push from a file instead"; gotErr.Recommendation != want {
		t.Errorf("Target.ModifyError() Recommendation = %q, want %q", gotErr.Recommendation, want)
	}
}

func TestTarget_ModifyError_dockerHintTakesPrecedence(t *testing.T) {
	opts := &Target{
		Type:         TargetTypeRemote,
		RawReference: "docker.io/alpine",
	}
	err := &oerrors.Error{
		Err: &errcode.ErrorResponse{
			URL:        &url.URL{Host: "registry-1.docker.io"},
			StatusCode: http.StatusUnauthorized,
		},
		Recommendation: "a recommendation from the command",
	}
	_, got := opts.ModifyError(&cobra.Command{}, err)
	var gotErr *oerrors.Error
	if !errors.As(got, &gotErr) {
		t.Fatalf("Target.ModifyError() error = %T, want *oerrors.Error", got)
	}
	if want := "Namespace seems missing"; !strings.HasPrefix(gotErr.Recommendation, want) {
		t.Errorf("Target.ModifyError() Recommendation = %q, want the docker.io namespace hint", gotErr.Recommendation)
	}
}

func TestTarget_NewDeleters_preserveScopeHint(t *testing.T) {
	opts := Target{
		RawReference: "registry.example.com/team/app:v1",
	}
	cmd := &cobra.Command{}
	ApplyFlags(&opts, cmd.Flags())
	if err := opts.Parse(cmd); err != nil {
		t.Fatalf("Target.Parse() error = %v", err)
	}
	lookup := properties.Resource{Registry: "registry.example.com", Path: "team/app"}
	tests := []struct {
		name    string
		create  func() (ResolvableDeleter, error)
		actions []string
		want    []string
	}{
		{
			name:    "blob deleter",
			create:  func() (ResolvableDeleter, error) { return opts.NewBlobDeleter(Common{}, slog.New(slog.DiscardHandler)) },
			actions: []string{auth.ActionPull, auth.ActionDelete},
			want:    []string{"repository:team/app:delete,pull"},
		},
		{
			name: "manifest deleter",
			create: func() (ResolvableDeleter, error) {
				return opts.NewManifestDeleter(Common{}, slog.New(slog.DiscardHandler))
			},
			actions: []string{auth.ActionPull, auth.ActionDelete, auth.ActionPush},
			want:    []string{"repository:team/app:delete,pull,push"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deleter, err := tt.create()
			if err != nil {
				t.Fatalf("create deleter error = %v", err)
			}
			ctx := registryutil.WithScopeHint(t.Context(), deleter, tt.actions...)
			var got []string
			for _, scope := range auth.GetScopesForResource(ctx, lookup) {
				got = append(got, scope.String())
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetScopesForResource(%v) = %v, want %v", lookup, got, tt.want)
			}
		})
	}
}

func TestTarget_ModifyError_noMatchingPlatform(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		wantModified  bool
		wantErrPrefix string
	}{
		{
			name:          "platform matches no manifest of the index",
			err:           fmt.Errorf("sha256:abc: %w: no matching manifest was found in the manifest list", errdef.ErrNotFound),
			wantModified:  false,
			wantErrPrefix: "Error:",
		},
		{
			name:          "manifest not found in the registry",
			err:           fmt.Errorf("sha256:abc: %w", errdef.ErrNotFound),
			wantModified:  true,
			wantErrPrefix: oerrors.RegistryErrorPrefix,
		},
		{
			name:          "message without the not found error",
			err:           errors.New("no matching manifest was found in the manifest list"),
			wantModified:  false,
			wantErrPrefix: "Error:",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &Target{Type: TargetTypeRemote, RawReference: "localhost:5000/test:latest"}
			cmd := &cobra.Command{}
			modified, got := opts.ModifyError(cmd, tt.err)
			if modified != tt.wantModified {
				t.Errorf("Target.ModifyError() modified = %v, want %v", modified, tt.wantModified)
			}
			if !errors.Is(got, tt.err) {
				t.Errorf("Target.ModifyError() got = %v, want %v", got, tt.err)
			}
			if cmd.ErrPrefix() != tt.wantErrPrefix {
				t.Errorf("Target.ModifyError() cmd.ErrPrefix() = %q, want %q", cmd.ErrPrefix(), tt.wantErrPrefix)
			}
		})
	}
}

func TestOpenReadonlyLayout(t *testing.T) {
	layoutDir := t.TempDir()
	if _, err := oci.New(layoutDir); err != nil {
		t.Fatalf("oci.New() error = %v", err)
	}

	tarPath := filepath.Join(t.TempDir(), "layout.tar")
	if err := writeTestLayoutTar(tarPath, layoutDir, false); err != nil {
		t.Fatalf("writeTestLayoutTar() error = %v", err)
	}

	nonTarPath := filepath.Join(t.TempDir(), "not-a-tar.txt")
	if err := os.WriteFile(nonTarPath, []byte("plain text"), 0600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	invalidDir := t.TempDir()
	missingPath := filepath.Join(t.TempDir(), "missing")

	tests := []struct {
		name       string
		path       string
		wantErr    error
		wantErrSub string
		wantNilFI  bool
	}{
		{
			name: "valid directory",
			path: layoutDir,
		},
		{
			name: "valid tar archive",
			path: tarPath,
		},
		{
			name:    "non-tar regular file",
			path:    nonTarPath,
			wantErr: ErrNotTarArchive,
		},
		{
			name:      "missing path",
			path:      missingPath,
			wantErr:   fs.ErrNotExist,
			wantNilFI: true,
		},
		{
			name:       "invalid layout directory",
			path:       invalidDir,
			wantErrSub: "failed to prepare OCI store from directory",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, fi, err := OpenReadonlyLayout(t.Context(), tt.path)
			if tt.wantErr != nil || tt.wantErrSub != "" {
				if err == nil {
					t.Fatalf("OpenReadonlyLayout(%q) error = nil, want error", tt.path)
				}
				if store != nil {
					t.Errorf("OpenReadonlyLayout(%q) store = %v, want nil", tt.path, store)
				}
				if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
					t.Errorf("OpenReadonlyLayout(%q) error = %v, want %v", tt.path, err, tt.wantErr)
				}
				if tt.wantErrSub != "" && !strings.Contains(err.Error(), tt.wantErrSub) {
					t.Errorf("OpenReadonlyLayout(%q) error = %q, want substring %q", tt.path, err.Error(), tt.wantErrSub)
				}
				if (fi == nil) != tt.wantNilFI {
					t.Errorf("OpenReadonlyLayout(%q) fi == nil is %v, want %v", tt.path, fi == nil, tt.wantNilFI)
				}
				return
			}
			if err != nil {
				t.Fatalf("OpenReadonlyLayout(%q) unexpected error = %v", tt.path, err)
			}
			if store == nil {
				t.Errorf("OpenReadonlyLayout(%q) store = nil, want non-nil", tt.path)
			}
			if fi == nil {
				t.Errorf("OpenReadonlyLayout(%q) fi = nil, want non-nil", tt.path)
			}
		})
	}
}

func TestTarget_NewReadonlyTarget_v7TarWithoutExtension(t *testing.T) {
	layoutDir := t.TempDir()
	if _, err := oci.New(layoutDir); err != nil {
		t.Fatalf("oci.New() error = %v", err)
	}

	tarPath := filepath.Join(t.TempDir(), "v7.img")
	if err := writeTestLayoutTar(tarPath, layoutDir, true); err != nil {
		t.Fatalf("writeTestLayoutTar() error = %v", err)
	}

	if _, _, err := OpenReadonlyLayout(t.Context(), tarPath); !errors.Is(err, ErrNotTarArchive) {
		t.Fatalf("OpenReadonlyLayout(%q) error = %v, want %v", tarPath, err, ErrNotTarArchive)
	}

	opts := Target{
		Type:         TargetTypeOCILayout,
		RawReference: tarPath + ":v1",
		Path:         tarPath,
		IsOCILayout:  true,
	}
	got, err := opts.NewReadonlyTarget(t.Context(), Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewReadonlyTarget(%q) error = %v", tarPath, err)
	}
	if got == nil {
		t.Fatalf("NewReadonlyTarget(%q) = nil, want non-nil", tarPath)
	}
}

func TestTarget_NewReadonlyTarget_missingPath(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing")
	opts := Target{
		Type:         TargetTypeOCILayout,
		RawReference: missingPath + ":latest",
		Path:         missingPath,
		IsOCILayout:  true,
	}
	_, err := opts.NewReadonlyTarget(t.Context(), Common{}, slog.New(slog.DiscardHandler))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("NewReadonlyTarget() error = %v, want wrapping fs.ErrNotExist", err)
	}
	if !strings.Contains(err.Error(), "failed to find path") {
		t.Errorf("NewReadonlyTarget() error = %q, want substring %q", err.Error(), "failed to find path")
	}
}

func TestTarget_NewReadonlyTarget_truncatedTar(t *testing.T) {
	tarPath := filepath.Join(t.TempDir(), "broken.tar")
	if err := os.WriteFile(tarPath, []byte("not a valid tar"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%q) error = %v", tarPath, err)
	}
	opts := Target{
		Type:         TargetTypeOCILayout,
		RawReference: tarPath + ":v1",
		Path:         tarPath,
		IsOCILayout:  true,
	}
	_, err := opts.NewReadonlyTarget(t.Context(), Common{}, slog.New(slog.DiscardHandler))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("NewReadonlyTarget() error = %v, want wrapping io.ErrUnexpectedEOF", err)
	}
	if !strings.Contains(err.Error(), "does not look like a tar archive") {
		t.Errorf("NewReadonlyTarget() error = %q, want substring %q", err.Error(), "does not look like a tar archive")
	}
}

func TestTarget_NewReadonlyTarget_truncatedIndexJSONDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0600); err != nil {
		t.Fatalf("os.WriteFile(oci-layout) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(`{"schemaVersion":2`), 0600); err != nil {
		t.Fatalf("os.WriteFile(index.json) error = %v", err)
	}
	opts := Target{
		Type:         TargetTypeOCILayout,
		RawReference: dir + ":v1",
		Path:         dir,
		IsOCILayout:  true,
	}
	_, err := opts.NewReadonlyTarget(t.Context(), Common{}, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("NewReadonlyTarget() error = nil, want non-nil")
	}
	if strings.Contains(err.Error(), "does not look like a tar archive") {
		t.Errorf("NewReadonlyTarget() error = %q, should not report directory as non-tar", err.Error())
	}
}

func writeTestLayoutTar(tarPath, dir string, v7 bool) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	fsys := os.DirFS(dir)
	if err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || path == "." {
			return walkErr
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = path
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	}); err != nil {
		_ = tw.Close()
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	raw := buf.Bytes()
	if v7 {
		if err := convertTarToV7(raw); err != nil {
			return err
		}
	}
	return os.WriteFile(tarPath, raw, 0600)
}

// convertTarToV7 clears the ustar magic/version fields and recomputes header
// checksums so IsTarFile cannot detect the archive by magic bytes.
func convertTarToV7(data []byte) error {
	const blockSize = 512
	var zeroBlock [blockSize]byte
	for off := 0; off+blockSize <= len(data); {
		hdr := data[off : off+blockSize]
		if bytes.Equal(hdr, zeroBlock[:]) {
			break
		}
		sizeStr := strings.Trim(string(hdr[124:136]), " \x00")
		size, err := strconv.ParseInt(sizeStr, 8, 64)
		if err != nil {
			return err
		}
		clear(hdr[257:265])
		copy(hdr[148:156], "        ")
		var sum int64
		for _, b := range hdr {
			sum += int64(b)
		}
		copy(hdr[148:156], fmt.Sprintf("%06o\x00 ", sum))
		off += blockSize + int((size+blockSize-1)/blockSize*blockSize)
	}
	return nil
}
