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

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"oras.land/oras/cmd/oras/internal/output"
)

// mapReferrers is a referrer list a test controls. It stands in for a registry
// that returns whatever it is given, including phantoms and a subject that does
// not match.
type mapReferrers struct {
	refs  map[digest.Digest][]ocispec.Descriptor
	err   error
	errAt digest.Digest
}

func (m mapReferrers) ListReferrers(_ context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if m.err != nil && (m.errAt == "" || m.errAt == desc.Digest) {
		return nil, m.err
	}
	return m.refs[desc.Digest], nil
}

func (m mapReferrers) ListingFailures(context.Context) ([]checkFinding, error) {
	return []checkFinding{}, nil
}

func runReferrerCheck(t *testing.T, layoutPath string, lister referrerLister, depth, count int) (string, error) {
	t.Helper()
	layout, err := newCheckLayout(layoutPath)
	if err != nil {
		t.Fatal(err)
	}
	if lister == nil {
		lister = newLayoutReferrerLister(layout)
	}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(context.Background(), layout, "example", []string{"v1"}, oras.DefaultResolveOptions, true, 0, textCheckOutput(printer), &referrerCheck{
		lister:   lister,
		maxDepth: depth,
		maxCount: count,
	})
	return out.String(), err
}

func Test_check_referrers_manifest(t *testing.T) {
	b := newLayoutBuilder(t)
	layer := b.blob(testLayerType, []byte("layer one"))
	manifest, _ := b.image(nil, layer)
	b.tag(manifest, "v1")
	sigLayer := b.blob(testLayerType, []byte("signature bytes"))
	sig, _ := b.image(&manifest, sigLayer)
	b.tag(sig, "sig")

	t.Run("without the flag a broken referrer is ignored", func(t *testing.T) {
		os.Remove(b.blobPath(sigLayer))
		out, err := runLayoutCheck(t, b.dir, "v1", nil)
		if err != nil {
			t.Fatalf("check failed: %v\n%s", err, out)
		}
		if strings.Contains(strings.Join(summary(out), "\n"), "Referrers:") {
			t.Errorf("referrers were reported without the flag\n%s", out)
		}
	})

	b.writeBlob(sigLayer, []byte("signature bytes"))
	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	got := summary(out)
	want := []string{"Checked 5 nodes: 5 verified, 0 failed", "Referrers: 1"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("summary = %q, want %q", got, want)
	}

	os.Remove(b.blobPath(sigLayer))
	out, err = runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Missing")
	if !strings.Contains(out, "Referrers: 1") {
		t.Errorf("the referrer was not counted\n%s", out)
	}
	if !strings.Contains(out, sigLayer.Digest.String()) {
		t.Errorf("the missing referrer layer is not named\n%s", out)
	}
}

func Test_check_referrers_tarLayout(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("tar layer")))
	b.tag(manifest, "v1")
	sig, _ := b.image(&manifest, b.blob(testLayerType, []byte("tar signature")))
	b.tag(sig, "sig")

	out, err := runReferrerCheck(t, b.tarball(), nil, 0, 0)
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	if got := strings.Join(summary(out), "\n"); got != "Checked 5 nodes: 5 verified, 0 failed\nReferrers: 1" {
		t.Errorf("summary = %q", got)
	}
}

func Test_check_referrers_indexAndUnrelatedIndex(t *testing.T) {
	b := newLayoutBuilder(t)
	l1 := b.blob(testLayerType, []byte("child one"))
	l2 := b.blob(testLayerType, []byte("child two"))
	m1, _ := b.image(nil, l1)
	m2, _ := b.image(nil, l2)
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: []ocispec.Descriptor{m1, m2}})
	b.tag(index, "v1")

	indexSigLayer := b.blob(testLayerType, []byte("index signature"))
	indexSig, _ := b.image(&index, indexSigLayer)
	b.tag(indexSig, "index-sig")
	childSigLayer := b.blob(testLayerType, []byte("child signature"))
	childSig, _ := b.image(&m1, childSigLayer)
	b.tag(childSig, "child-sig")

	// An index that merely contains the manifest is not a referrer. Its missing
	// layer must not fail the check.
	strayLayer := b.blob(testLayerType, []byte("stray layer"))
	stray, _ := b.image(nil, strayLayer)
	os.Remove(b.blobPath(strayLayer))
	strayIndex := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: []ocispec.Descriptor{m1, stray}})
	b.tag(strayIndex, "other")

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	got := strings.Join(summary(out), "\n")
	if !strings.Contains(got, "Referrers: 2") || strings.Contains(out, "Missing:") {
		t.Errorf("summary = %q", got)
	}
	if strings.Contains(out, strayLayer.Digest.String()) || strings.Contains(out, stray.Digest.String()) {
		t.Errorf("an unrelated index was checked\n%s", out)
	}

	os.Remove(b.blobPath(childSigLayer))
	out, err = runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Missing")
	if !strings.Contains(out, childSigLayer.Digest.String()) {
		t.Errorf("the child manifest's referrer was not checked\n%s", out)
	}
}

func Test_check_referrers_corruptReferrerKeepsTheArtifact(t *testing.T) {
	b := newLayoutBuilder(t)
	layer := b.blob(testLayerType, []byte("layer"))
	manifest, _ := b.image(nil, layer)
	b.tag(manifest, "v1")
	sig, _ := b.image(&manifest)
	b.tag(sig, "sig")
	b.writeBlob(sig, bytes.Repeat([]byte("x"), int(sig.Size)))

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Corrupt")
	if !strings.Contains(out, sig.Digest.String()) {
		t.Errorf("the corrupt referrer is not named\n%s", out)
	}
	if !strings.Contains(out, "Checked ") || strings.Contains(out, "Warning:") {
		t.Errorf("summary = %q", summary(out))
	}
	// The artifact's own nodes were still checked.
	if strings.Count(out, "Verified ") < 3 {
		t.Errorf("the artifact was not checked before the referrer\n%s", out)
	}
}

func Test_check_referrers_missingArtifactIsNotAWarning(t *testing.T) {
	b := newLayoutBuilder(t)
	missing := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("absent artifact"), Size: 8}
	b.tag(missing, "v1")
	sigLayer := b.blob(testLayerType, []byte("still here"))
	sig, _ := b.image(&missing, sigLayer)
	b.tag(sig, "sig")

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Missing")
	if strings.Contains(out, "Warning:") {
		t.Errorf("the requested artifact was downgraded to a warning\n%s", out)
	}
	if !strings.Contains(out, missing.Digest.String()) {
		t.Errorf("the missing artifact is not named\n%s", out)
	}
	if !strings.Contains(out, "Referrers: 1") || !strings.Contains(out, "Verified ") {
		t.Errorf("the intact referrer was not checked\n%s", out)
	}
}

func Test_check_referrers_corruptArtifactIsNotAWarning(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	b.writeBlob(manifest, bytes.Repeat([]byte("x"), int(manifest.Size)))
	sig, _ := b.image(&manifest)
	b.tag(sig, "sig")

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Corrupt")
	if strings.Contains(out, "Warning:") {
		t.Errorf("the requested artifact was downgraded to a warning\n%s", out)
	}
}

func Test_check_referrers_unreadableLayoutManifest(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	other := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("unreadable"), Size: 4}
	b.tag(other, "other")

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Missing")
	if !strings.Contains(out, other.Digest.String()) {
		t.Errorf("the unreadable manifest is not named\n%s", out)
	}
}

func Test_check_referrers_phantomAndSubjectMismatch(t *testing.T) {
	b := newLayoutBuilder(t)
	layer := b.blob(testLayerType, []byte("child layer"))
	child, _ := b.image(nil, layer)
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: []ocispec.Descriptor{child}})
	b.tag(index, "v1")
	sigLayer := b.blob(testLayerType, []byte("real signature"))
	sig, _ := b.image(&index, sigLayer)
	b.tag(sig, "sig")
	// Listed as a referrer, but its subject names something else.
	other := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("someone else"), Size: 3}
	mismatch, _ := b.image(&other)
	b.tag(mismatch, "mismatch")

	lister := mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
		index.Digest: {child, sig, mismatch},
	}}
	out, err := runReferrerCheck(t, b.dir, lister, 0, 0)
	wantFailure(t, out, err, "Invalid")
	if !strings.Contains(out, mismatch.Digest.String()) {
		t.Errorf("the mismatched subject is not named\n%s", out)
	}
	if !strings.Contains(out, "Referrers: 1") {
		t.Errorf("the real referrer was not counted\n%s", out)
	}
	// The phantom child is not reported as invalid and its layer was already part of the index.
	if strings.Count(out, "Invalid:") != 1 {
		t.Errorf("phantom child was not dropped\n%s", out)
	}
}

func Test_check_referrers_cycle(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	firstLayer := b.blob(testLayerType, []byte("first referrer"))
	first, _ := b.image(&manifest, firstLayer)
	b.tag(first, "first")
	second, _ := b.image(&first, b.blob(testLayerType, []byte("second referrer")))
	b.tag(second, "second")

	lister := mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
		manifest.Digest: {first},
		first.Digest:    {second},
		second.Digest:   {first}, // back edge, already visited
	}}
	out, err := runReferrerCheck(t, b.dir, lister, 0, 0)
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	if got := strings.Join(summary(out), "\n"); got != "Checked 7 nodes: 7 verified, 0 failed\nReferrers: 2" {
		t.Errorf("summary = %q", got)
	}
}

func Test_check_referrers_ofAReferrer(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	first, _ := b.image(&manifest, b.blob(testLayerType, []byte("first")))
	b.tag(first, "first")
	nestedLayer := b.blob(testLayerType, []byte("nested"))
	nested, _ := b.image(&first, nestedLayer)
	b.tag(nested, "nested")
	os.Remove(b.blobPath(nestedLayer))

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Missing")
	if !strings.Contains(out, "Referrers: 2") || !strings.Contains(out, nestedLayer.Digest.String()) {
		t.Errorf("the nested referrer was not checked\n%s", out)
	}
}

func Test_check_referrers_limits(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	first, _ := b.image(&manifest, b.blob(testLayerType, []byte("first")))
	b.tag(first, "first")
	deepLayer := b.blob(testLayerType, []byte("too deep"))
	deep, _ := b.image(&first, deepLayer)
	b.tag(deep, "deep")
	os.Remove(b.blobPath(deepLayer))

	t.Run("depth", func(t *testing.T) {
		out, err := runReferrerCheck(t, b.dir, nil, 1, 0)
		wantFailure(t, out, err, "Unable to check")
		if strings.Contains(out, deepLayer.Digest.String()) {
			t.Errorf("a referrer past the depth limit was checked\n%s", out)
		}
		if !strings.Contains(out, "Referrers: 1") || !strings.Contains(out, "limit") {
			t.Errorf("summary = %q", summary(out))
		}
	})

	t.Run("count", func(t *testing.T) {
		b.writeBlob(deepLayer, []byte("too deep"))
		extra, _ := b.image(&manifest, b.blob(testLayerType, []byte("extra")))
		b.tag(extra, "extra")
		out, err := runReferrerCheck(t, b.dir, nil, 0, 1)
		wantFailure(t, out, err, "Unable to check")
		if !strings.Contains(out, "Referrers: 1") {
			t.Errorf("summary = %q", summary(out))
		}
	})
}

func Test_check_referrers_listingFailure(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	lister := mapReferrers{err: errors.New("registry unavailable")}

	out, err := runReferrerCheck(t, b.dir, lister, 0, 0)
	wantFailure(t, out, err, "Unable to check")
	if !strings.Contains(out, "failed to list referrers") || !strings.Contains(out, "Referrers: 0") {
		t.Errorf("summary = %q", summary(out))
	}
	if strings.Count(out, "Verified ") < 3 {
		t.Errorf("the artifact was not checked before the listing failed\n%s", out)
	}
	if strings.Contains(err.Error(), "registry unavailable") {
		t.Errorf("the summary error wraps the listing error: %v", err)
	}
}

func Test_checkCmd_includeReferrers(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("cmd layer")))
	b.tag(manifest, "v1")
	sig, _ := b.image(&manifest, b.blob(testLayerType, []byte("cmd signature")))
	b.tag(sig, "sig")

	out, err := runCheckCmd(t, "--include-referrers", "--oci-layout", b.dir+":v1")
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Referrers: 1") || !strings.Contains(out, "0 failed") {
		t.Errorf("out = %q", out)
	}

	if _, err := runCheckCmd(t, "--include-referrers", "--oci-layout", b.dir); err == nil || !strings.Contains(err.Error(), "--include-referrers needs an artifact reference") {
		t.Errorf("err = %v", err)
	}
	if _, err := runCheckCmd(t, "--include-referrers", "--oci-layout-path", b.dir); err == nil || !strings.Contains(err.Error(), "--include-referrers needs an artifact reference") {
		t.Errorf("err = %v", err)
	}
}

func Test_check_referrers_registryAPI(t *testing.T) {
	layerData := []byte("registry layer")
	configData := []byte(`{"k":"v"}`)
	layer := ocispec.Descriptor{MediaType: testLayerType, Digest: digest.FromBytes(layerData), Size: int64(len(layerData))}
	config := ocispec.Descriptor{MediaType: "application/vnd.test.config", Digest: digest.FromBytes(configData), Size: int64(len(configData))}
	manifestData, err := json.Marshal(ocispec.Manifest{
		Versioned: specVersion, MediaType: ocispec.MediaTypeImageManifest, Config: config, Layers: []ocispec.Descriptor{layer},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(manifestData), Size: int64(len(manifestData))}
	sigConfigData := []byte(`{"sig":true}`)
	sigConfig := ocispec.Descriptor{MediaType: "application/vnd.test.config", Digest: digest.FromBytes(sigConfigData), Size: int64(len(sigConfigData))}
	sigLayerData := []byte("registry signature")
	sigLayer := ocispec.Descriptor{MediaType: testLayerType, Digest: digest.FromBytes(sigLayerData), Size: int64(len(sigLayerData))}
	subject := manifest
	sigData, err := json.Marshal(ocispec.Manifest{
		Versioned: specVersion, MediaType: ocispec.MediaTypeImageManifest, Config: sigConfig, Layers: []ocispec.Descriptor{sigLayer}, Subject: &subject,
	})
	if err != nil {
		t.Fatal(err)
	}
	sig := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(sigData), Size: int64(len(sigData))}
	bodies := map[digest.Digest][]byte{
		layer.Digest: layerData, config.Digest: configData, manifest.Digest: manifestData,
		sigConfig.Digest: sigConfigData, sigLayer.Digest: sigLayerData, sig.Digest: sigData,
	}
	index, err := json.Marshal(ocispec.Index{Versioned: specVersion, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{sig}})
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/" || r.URL.Path == "/v2":
			w.WriteHeader(http.StatusOK)
		case strings.Contains(r.URL.Path, "/referrers/"):
			w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
			if !strings.HasSuffix(r.URL.Path, manifest.Digest.String()) {
				_, _ = w.Write([]byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`))
				return
			}
			_, _ = w.Write(index)
		case strings.Contains(r.URL.Path, "/manifests/"):
			ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			var desc ocispec.Descriptor
			switch ref {
			case "v1", manifest.Digest.String():
				desc = manifest
			case sig.Digest.String():
				desc = sig
			default:
				http.NotFound(w, r)
				return
			}
			data := bodies[desc.Digest]
			w.Header().Set("Content-Type", desc.MediaType)
			w.Header().Set("Docker-Content-Digest", desc.Digest.String())
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
		case strings.Contains(r.URL.Path, "/blobs/"):
			dgst := digest.Digest(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			data, ok := bodies[dgst]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	host := strings.TrimPrefix(server.URL, "http://")
	out, err := runCheckCmd(t, "--include-referrers", "--distribution-spec", "v1.1-referrers-api", "--plain-http", host+"/test/artifact:v1")
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Referrers: 1") || !strings.Contains(out, "0 failed") {
		t.Errorf("out = %q", out)
	}
}

// fetchCounter counts fetches of each digest and otherwise reads the layout.
// VerifyGraph fetches through several goroutines, so the count is locked.
type fetchCounter struct {
	*checkLayout
	mu sync.Mutex
	n  map[digest.Digest]int
}

func (f *fetchCounter) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	f.mu.Lock()
	if f.n == nil {
		f.n = map[digest.Digest]int{}
	}
	f.n[target.Digest]++
	f.mu.Unlock()
	return f.checkLayout.Fetch(ctx, target)
}

func (f *fetchCounter) count(d digest.Digest) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n[d]
}

// failAfter fetches digest the first allow times and then fails.
// Fetches of that digest can overlap, so the count is locked.
type failAfter struct {
	*checkLayout
	mu     sync.Mutex
	digest digest.Digest
	allow  int
	hits   int
}

func (f *failAfter) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	if target.Digest == f.digest {
		f.mu.Lock()
		f.hits++
		over := f.hits > f.allow
		f.mu.Unlock()
		if over {
			return nil, errors.New("index unreadable")
		}
	}
	return f.checkLayout.Fetch(ctx, target)
}

func Test_check_referrers_countStopsBeforeFetch(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	first, _ := b.image(&manifest, b.blob(testLayerType, []byte("first")))
	b.tag(first, "first")
	secondLayer := b.blob(testLayerType, []byte("second layer"))
	second, _ := b.image(&manifest, secondLayer)
	b.tag(second, "second")
	os.Remove(b.blobPath(secondLayer))

	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	counter := &fetchCounter{checkLayout: layout}
	lister := mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
		manifest.Digest: {first, second},
	}}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(context.Background(), counter, "example", []string{"v1"}, oras.DefaultResolveOptions, true, 0, textCheckOutput(printer), &referrerCheck{
		lister:   lister,
		maxCount: 1,
	})
	got := out.String()
	wantFailure(t, got, err, "Unable to check")
	if n := counter.count(second.Digest); n != 0 {
		t.Errorf("the referrer past the count was fetched %d times", n)
	}
	if strings.Contains(got, secondLayer.Digest.String()) {
		t.Errorf("a referrer past the count was checked\n%s", got)
	}
	if !strings.Contains(got, "Referrers: 1") {
		t.Errorf("summary = %q", summary(got))
	}
}

func Test_check_referrers_failedConfirmationCounts(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	other := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("someone else"), Size: 3}
	mismatch, _ := b.image(&other)
	b.tag(mismatch, "mismatch")
	secondLayer := b.blob(testLayerType, []byte("second layer"))
	second, _ := b.image(&manifest, secondLayer)
	b.tag(second, "second")

	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	counter := &fetchCounter{checkLayout: layout}
	lister := mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
		manifest.Digest: {mismatch, second},
	}}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(context.Background(), counter, "example", []string{"v1"}, oras.DefaultResolveOptions, true, 0, textCheckOutput(printer), &referrerCheck{
		lister:   lister,
		maxCount: 1,
	})
	got := out.String()
	wantFailure(t, got, err, "Unable to check")
	if !strings.Contains(got, "Invalid:") || !strings.Contains(got, mismatch.Digest.String()) {
		t.Errorf("the mismatched referrer was not reported\n%s", got)
	}
	if counter.count(second.Digest) != 0 || strings.Contains(got, secondLayer.Digest.String()) {
		t.Errorf("a referrer past a failed confirmation was fetched\n%s", got)
	}
	if strings.Contains(got, "Referrers: 1") {
		t.Errorf("a referrer past the count was confirmed\n%s", got)
	}
}

func Test_check_referrers_unreadableIndexIsNotAPass(t *testing.T) {
	b := newLayoutBuilder(t)
	layer := b.blob(testLayerType, []byte("child layer"))
	child, _ := b.image(nil, layer)
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: []ocispec.Descriptor{child}})
	b.tag(index, "v1")
	sigLayer := b.blob(testLayerType, []byte("real signature"))
	sig, _ := b.image(&index, sigLayer)
	b.tag(sig, "sig")

	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	// The artifact walk reads the index once. The referrer walk must not treat
	// a later failure as an empty child list.
	src := &failAfter{checkLayout: layout, digest: index.Digest, allow: 1}
	lister := mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
		index.Digest: {child, sig},
	}}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(context.Background(), src, "example", []string{"v1"}, oras.DefaultResolveOptions, true, 0, textCheckOutput(printer), &referrerCheck{lister: lister})
	got := out.String()
	wantFailure(t, got, err, "Unable to check")
	if !strings.Contains(got, "cannot be listed") || !strings.Contains(got, index.Digest.String()) {
		t.Errorf("the unreadable index is not named\n%s", got)
	}
	if strings.Contains(got, "Invalid:") {
		t.Errorf("an unfiltered referrer list was judged\n%s", got)
	}
	if strings.Contains(got, sigLayer.Digest.String()) {
		t.Errorf("referrers were checked from an index that could not be read\n%s", got)
	}
}

func Test_check_referrers_platformLeavesIndexReferrers(t *testing.T) {
	b := newLayoutBuilder(t)
	amd, _ := b.image(nil, b.blob(testLayerType, []byte("amd layer")))
	arm, _ := b.image(nil, b.blob(testLayerType, []byte("arm layer")))
	attestation, _ := b.image(nil, b.blob(testLayerType, []byte("attestation")))
	attestation.Annotations = map[string]string{"vnd.docker.reference.type": attestationManifestType}
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specVersion,
		Manifests: []ocispec.Descriptor{
			withPlatform(amd, "linux", "amd64"),
			withPlatform(arm, "linux", "arm64"),
			attestation,
		},
	})
	b.tag(index, "v1")
	sig, _ := b.image(&index, b.blob(testLayerType, []byte("index signature")))
	b.tag(sig, "sig")
	platformSig, _ := b.image(&amd, b.blob(testLayerType, []byte("platform signature")))
	b.tag(platformSig, "platform-sig")

	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	opts := oras.DefaultResolveOptions
	opts.TargetPlatform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(context.Background(), layout, "example", []string{"v1"}, opts, true, 0, textCheckOutput(printer), &referrerCheck{
		lister: newLayoutReferrerLister(layout),
	})
	got := out.String()
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, got)
	}
	if !strings.Contains(got, "1 referrer and 1 attestation manifest of the multi-platform index are not checked with --platform") {
		t.Errorf("summary = %q", summary(got))
	}
	// The platform manifest's own referrer is checked. The index's referrer is the one named as left out.
	if !strings.Contains(got, "Referrers: 1") || !strings.Contains(got, "0 failed") {
		t.Errorf("summary = %q", summary(got))
	}

	t.Run("nothing on the index", func(t *testing.T) {
		plain := newLayoutBuilder(t)
		one, _ := plain.image(nil, plain.blob(testLayerType, []byte("one")))
		two, _ := plain.image(nil, plain.blob(testLayerType, []byte("two")))
		idx := plain.json(ocispec.MediaTypeImageIndex, ocispec.Index{
			Versioned: specVersion,
			Manifests: []ocispec.Descriptor{withPlatform(one, "linux", "amd64"), withPlatform(two, "linux", "arm64")},
		})
		plain.tag(idx, "v1")
		lay, err := newCheckLayout(plain.dir)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		pr := output.NewPrinter(&buf, &buf)
		err = runCheckSession(context.Background(), lay, "example", []string{"v1"}, opts, true, 0, textCheckOutput(pr), &referrerCheck{
			lister: newLayoutReferrerLister(lay),
		})
		text := buf.String()
		if err != nil {
			t.Fatalf("check failed: %v\n%s", err, text)
		}
		if strings.Contains(text, "multi-platform index") {
			t.Errorf("a note was printed when the index had nothing to leave out\n%s", text)
		}
	})

	t.Run("index referrers cannot be listed", func(t *testing.T) {
		lister := mapReferrers{err: errors.New("registry unavailable"), errAt: index.Digest}
		var buf bytes.Buffer
		pr := output.NewPrinter(&buf, &buf)
		pr.Verbose = true
		err := runCheckSession(context.Background(), layout, "example", []string{"v1"}, opts, true, 0, textCheckOutput(pr), &referrerCheck{lister: lister})
		text := buf.String()
		wantFailure(t, text, err, "Unable to check")
		if !strings.Contains(text, "failed to list referrers") || strings.Contains(text, "multi-platform index are not checked") {
			t.Errorf("summary = %q", summary(text))
		}
	})
}

// plainStorage is a target that can store blobs but cannot list referrers.
type plainStorage struct{}

func (plainStorage) Fetch(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}

func (plainStorage) Exists(context.Context, ocispec.Descriptor) (bool, error) {
	return false, nil
}

func (plainStorage) Resolve(context.Context, string) (ocispec.Descriptor, error) {
	return ocispec.Descriptor{}, errors.New("not used")
}

func Test_newReferrerLister_unsupportedTarget(t *testing.T) {
	_, err := newReferrerLister(plainStorage{}, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot list referrers") {
		t.Fatalf("err = %v", err)
	}
}

// errorListings fails while preparing the referrer index, before any referrer is fetched.
type errorListings struct{}

func (errorListings) ListReferrers(context.Context, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return nil, nil
}

func (errorListings) ListingFailures(context.Context) ([]checkFinding, error) {
	return nil, errors.New("unreadable index.json")
}

func Test_check_referrers_listingIndexFails(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	out, err := runReferrerCheck(t, b.dir, errorListings{}, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "unreadable index.json") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Count(out, "Verified ") < 3 {
		t.Errorf("the artifact was not checked before listing failed\n%s", out)
	}
}

func Test_check_referrers_cancelledBeforeListing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	session := &checkSession{referrers: &referrerCheck{lister: mapReferrers{}}}
	_, _, _, err := session.checkReferrers(ctx, &checker{}, ocispec.Descriptor{Digest: digest.FromString("root")}, map[digest.Digest]bool{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func Test_layoutReferrerLister_scanProblems(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	// A second copy of the same manifest is not read again.
	b.tag(manifest, "again")
	blob := b.blob(testLayerType, []byte("not a manifest"))
	b.tag(blob, "blob")
	huge := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("huge"), Size: maxCheckManifestSize + 1}
	b.tag(huge, "huge")
	bad := b.blob(ocispec.MediaTypeImageManifest, []byte("not json"))
	b.tag(bad, "bad")

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	if err == nil {
		t.Fatalf("check passed\n%s", out)
	}
	if !strings.Contains(out, huge.Digest.String()) || !strings.Contains(out, "larger than the limit") {
		t.Errorf("the oversized manifest was read or not reported\n%s", out)
	}
	if !strings.Contains(out, bad.Digest.String()) || !strings.Contains(out, "is not a manifest") {
		t.Errorf("the invalid manifest was not reported\n%s", out)
	}
	if strings.Contains(out, blob.Digest.String()) {
		t.Errorf("a non-manifest index entry was treated as a referrer\n%s", out)
	}
}

func Test_layoutReferrerLister_cancelled(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	lister := newLayoutReferrerLister(layout)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := lister.ListingFailures(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListingFailures() err = %v", err)
	}
	if _, err := lister.ListReferrers(ctx, manifest); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListReferrers() err = %v", err)
	}
}

func Test_check_referrers_skippedIndexChild(t *testing.T) {
	b := newLayoutBuilder(t)
	layer := b.blob(testLayerType, []byte("child bytes"))
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specVersion,
		Manifests: []ocispec.Descriptor{layer},
	})
	b.tag(index, "v1")
	sig, _ := b.image(&index, b.blob(testLayerType, []byte("signature")))
	b.tag(sig, "sig")

	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	if err != nil {
		t.Fatalf("check failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Referrers: 1") {
		t.Errorf("summary = %q", summary(out))
	}
}

func Test_check_referrers_indexCannotBeParsed(t *testing.T) {
	b := newLayoutBuilder(t)
	bad := b.blob(ocispec.MediaTypeImageIndex, []byte("not-json"))
	b.tag(bad, "v1")
	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Invalid")
	if !strings.Contains(out, bad.Digest.String()) {
		t.Errorf("the index is not named\n%s", out)
	}
}

func Test_check_referrers_indexTooLargeToList(t *testing.T) {
	b := newLayoutBuilder(t)
	child, _ := b.image(nil, b.blob(testLayerType, []byte("child")))
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: []ocispec.Descriptor{child}})
	index.Size = maxCheckManifestSize + 1
	b.tag(index, "v1")
	out, err := runReferrerCheck(t, b.dir, nil, 0, 0)
	wantFailure(t, out, err, "Unable to check")
	if !strings.Contains(out, "larger than the limit") || !strings.Contains(out, index.Digest.String()) {
		t.Errorf("the oversized index was read or not reported\n%s", out)
	}
}

func Test_check_referrers_rejectedReferrer(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")

	t.Run("too large", func(t *testing.T) {
		huge := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("huge referrer"), Size: maxCheckManifestSize + 1}
		out, err := runReferrerCheck(t, b.dir, mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
			manifest.Digest: {huge},
		}}, 0, 0)
		wantFailure(t, out, err, "Unable to check")
		if !strings.Contains(out, "larger than the limit") || !strings.Contains(out, "Referrers: 0") {
			t.Errorf("summary = %q", summary(out))
		}
	})

	t.Run("missing", func(t *testing.T) {
		missing := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("absent referrer"), Size: 8}
		out, err := runReferrerCheck(t, b.dir, mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
			manifest.Digest: {missing},
		}}, 0, 0)
		wantFailure(t, out, err, "Missing")
		if !strings.Contains(out, missing.Digest.String()) {
			t.Errorf("the missing referrer is not named\n%s", out)
		}
	})

	t.Run("not a manifest", func(t *testing.T) {
		bad := b.blob(ocispec.MediaTypeImageManifest, []byte("not json"))
		out, err := runReferrerCheck(t, b.dir, mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
			manifest.Digest: {bad},
		}}, 0, 0)
		wantFailure(t, out, err, "Invalid")
		if !strings.Contains(out, "not a manifest") {
			t.Errorf("summary = %q", summary(out))
		}
	})

	t.Run("subject size and media type", func(t *testing.T) {
		sized := manifest
		sized.Size++
		bySize, _ := b.image(&sized, b.blob(testLayerType, []byte("size")))
		typed := manifest
		typed.MediaType = "application/vnd.test.other"
		byType, _ := b.image(&typed, b.blob(testLayerType, []byte("type")))
		out, err := runReferrerCheck(t, b.dir, mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
			manifest.Digest: {bySize, byType},
		}}, 0, 0)
		if err == nil || strings.Count(out, "Invalid:") != 2 {
			t.Fatalf("err = %v, invalid lines = %d\n%s", err, strings.Count(out, "Invalid:"), out)
		}
		if !strings.Contains(out, bySize.Digest.String()) || !strings.Contains(out, byType.Digest.String()) {
			t.Errorf("a mismatched referrer is not named\n%s", out)
		}
	})
}

// cancelOnDigest cancels ctx when digest is fetched, so the referrer walk stops.
type cancelOnDigest struct {
	*checkLayout
	digest digest.Digest
	cancel context.CancelFunc
}

func (s *cancelOnDigest) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	if target.Digest == s.digest {
		s.cancel()
		return nil, context.Canceled
	}
	return s.checkLayout.Fetch(ctx, target)
}

func Test_check_referrers_walkStopped(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	b.tag(manifest, "v1")
	layer := b.blob(testLayerType, []byte("referrer layer"))
	sig, _ := b.image(&manifest, layer)
	b.tag(sig, "sig")
	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(ctx, &cancelOnDigest{checkLayout: layout, digest: layer.Digest, cancel: cancel}, "example", []string{"v1"}, oras.DefaultResolveOptions, true, 0, textCheckOutput(printer), &referrerCheck{
		lister: newLayoutReferrerLister(layout),
	})
	got := out.String()
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v\n%s", err, got)
	}
	if len(summary(got)) != 0 {
		t.Errorf("a stopped check printed a summary: %q", summary(got))
	}
}

func Test_mergeWarnings_duplicateAndPath(t *testing.T) {
	same := digest.FromString("same warning")
	base := []checkFinding{{desc: ocispec.Descriptor{Digest: same}, class: classMissing}}
	extra := []checkFinding{
		{desc: ocispec.Descriptor{Digest: same}, class: classMissing},
		{path: "layout", class: classUnchecked},
		{desc: ocispec.Descriptor{Digest: digest.FromString("other")}, class: classMissing},
	}
	got := mergeWarnings(base, extra)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	if got[1].path != "layout" || got[2].desc.Digest != extra[2].desc.Digest {
		t.Fatalf("got = %+v", got)
	}
}

func Test_platformReferrerGap_indexCannotBeRead(t *testing.T) {
	b := newLayoutBuilder(t)
	manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: []ocispec.Descriptor{manifest}})
	b.tag(index, "v1")
	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	sig := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("index sig"), Size: 3}
	session := &checkSession{
		src: &failAfter{checkLayout: layout, digest: index.Digest, allow: 0},
		referrers: &referrerCheck{lister: mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
			index.Digest: {sig},
		}}},
	}
	note, finding, err := session.platformReferrerGap(context.Background(), index)
	if err != nil || note != "" || finding == nil {
		t.Fatalf("note = %q, finding = %v, err = %v", note, finding, err)
	}
	if finding.class != classUnchecked || !strings.Contains(finding.err.Error(), "cannot be listed") {
		t.Fatalf("finding = %+v", finding)
	}
}

func Test_platformReferrerGap_noteWording(t *testing.T) {
	att := func(name string) ocispec.Descriptor {
		return ocispec.Descriptor{
			MediaType:   ocispec.MediaTypeImageManifest,
			Digest:      digest.FromString(name),
			Size:        1,
			Annotations: map[string]string{"vnd.docker.reference.type": attestationManifestType},
		}
	}
	ref := func(name string) ocispec.Descriptor {
		return ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString(name), Size: 2}
	}
	cases := []struct {
		name     string
		children []ocispec.Descriptor
		refs     []ocispec.Descriptor
		want     string
	}{
		{name: "one referrer", children: []ocispec.Descriptor{ref("child")}, refs: []ocispec.Descriptor{ref("only")}, want: "1 referrer of the multi-platform index is not checked with --platform"},
		{name: "one attestation", children: []ocispec.Descriptor{att("only-att")}, want: "1 attestation manifest of the multi-platform index is not checked with --platform"},
		{name: "several of each", children: []ocispec.Descriptor{att("att-a"), att("att-b")}, refs: []ocispec.Descriptor{ref("r1"), ref("r2")}, want: "2 referrers and 2 attestation manifests of the multi-platform index are not checked with --platform"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newLayoutBuilder(t)
			index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{Versioned: specVersion, Manifests: tc.children})
			b.tag(index, "v1")
			layout, err := newCheckLayout(b.dir)
			if err != nil {
				t.Fatal(err)
			}
			session := &checkSession{
				src: layout,
				referrers: &referrerCheck{lister: mapReferrers{refs: map[digest.Digest][]ocispec.Descriptor{
					index.Digest: tc.refs,
				}}},
			}
			note, finding, err := session.platformReferrerGap(context.Background(), index)
			if err != nil || finding != nil || note != tc.want {
				t.Fatalf("note = %q, finding = %v, err = %v", note, finding, err)
			}
		})
	}
}

// cancelIndexList cancels while the multi-platform index referrers are listed.
type cancelIndexList struct {
	digest digest.Digest
	cancel context.CancelFunc
}

func (c cancelIndexList) ListReferrers(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if desc.Digest == c.digest {
		c.cancel()
		return nil, context.Canceled
	}
	return nil, nil
}

func (c cancelIndexList) ListingFailures(context.Context) ([]checkFinding, error) {
	return nil, nil
}

func Test_check_referrers_platformGapStopped(t *testing.T) {
	b := newLayoutBuilder(t)
	amd, _ := b.image(nil, b.blob(testLayerType, []byte("amd")))
	index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specVersion,
		Manifests: []ocispec.Descriptor{withPlatform(amd, "linux", "amd64")},
	})
	b.tag(index, "v1")
	layout, err := newCheckLayout(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := oras.DefaultResolveOptions
	opts.TargetPlatform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(ctx, layout, "example", []string{"v1"}, opts, true, 0, textCheckOutput(printer), &referrerCheck{
		lister: cancelIndexList{digest: index.Digest, cancel: cancel},
	})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
}

func Test_check_referrers_platformResolve(t *testing.T) {
	opts := oras.DefaultResolveOptions
	opts.TargetPlatform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}

	t.Run("missing tag", func(t *testing.T) {
		b := newLayoutBuilder(t)
		manifest, _ := b.image(nil, b.blob(testLayerType, []byte("layer")))
		b.tag(manifest, "v1")
		layout, err := newCheckLayout(b.dir)
		if err != nil {
			t.Fatal(err)
		}
		err = runCheckSession(context.Background(), layout, "example", []string{"missing"}, opts, true, 0, textCheckOutput(output.NewPrinter(&bytes.Buffer{}, &bytes.Buffer{})), &referrerCheck{
			lister: newLayoutReferrerLister(layout),
		})
		if err == nil || !strings.Contains(err.Error(), "failed to resolve") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("platform not in the index", func(t *testing.T) {
		b := newLayoutBuilder(t)
		arm, _ := b.image(nil, b.blob(testLayerType, []byte("arm")))
		index := b.json(ocispec.MediaTypeImageIndex, ocispec.Index{
			Versioned: specVersion,
			Manifests: []ocispec.Descriptor{withPlatform(arm, "linux", "arm64")},
		})
		b.tag(index, "v1")
		layout, err := newCheckLayout(b.dir)
		if err != nil {
			t.Fatal(err)
		}
		err = runCheckSession(context.Background(), layout, "example", []string{"v1"}, opts, true, 0, textCheckOutput(output.NewPrinter(&bytes.Buffer{}, &bytes.Buffer{})), &referrerCheck{
			lister: newLayoutReferrerLister(layout),
		})
		if err == nil || !strings.Contains(err.Error(), "failed to resolve") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("not an index", func(t *testing.T) {
		b := newLayoutBuilder(t)
		layer := b.blob(testLayerType, []byte("one manifest"))
		config := b.json(ocispec.MediaTypeImageConfig, ocispec.Image{Platform: ocispec.Platform{OS: "linux", Architecture: "amd64"}})
		manifest := b.json(ocispec.MediaTypeImageManifest, ocispec.Manifest{
			Versioned: specVersion, MediaType: ocispec.MediaTypeImageManifest, Config: config, Layers: []ocispec.Descriptor{layer},
		})
		b.tag(manifest, "v1")
		sig, _ := b.image(&manifest, b.blob(testLayerType, []byte("signature")))
		b.tag(sig, "sig")
		out, err := runPlatformReferrerCheck(t, b.dir, opts)
		if err != nil {
			t.Fatalf("check failed: %v\n%s", err, out)
		}
		if strings.Contains(out, "multi-platform index") || !strings.Contains(out, "Referrers: 1") {
			t.Errorf("summary = %q", summary(out))
		}
	})
}

func runPlatformReferrerCheck(t *testing.T, layoutPath string, opts oras.ResolveOptions) (string, error) {
	t.Helper()
	layout, err := newCheckLayout(layoutPath)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printer := output.NewPrinter(&out, &out)
	printer.Verbose = true
	err = runCheckSession(context.Background(), layout, "example", []string{"v1"}, opts, true, 0, textCheckOutput(printer), &referrerCheck{
		lister: newLayoutReferrerLister(layout),
	})
	return out.String(), err
}
