// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package airgap_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	internalio "github.com/k0sproject/k0s/internal/io"
	"github.com/k0sproject/k0s/pkg/airgap"

	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
	imagespecv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"

	"github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOCIArtifactsBundler_ReportsWhyBundlingFailed(t *testing.T) {
	blobs := make(map[digest.Digest]imagespecv1.Descriptor)
	addBlob := func(mediaType string, data []byte) imagespecv1.Descriptor {
		desc := content.NewDescriptorFromBytes(mediaType, data)
		desc.Data = data
		blobs[desc.Digest] = desc
		desc.Data = nil
		return desc
	}
	addManifest := func(config, layer imagespecv1.Descriptor) imagespecv1.Descriptor {
		data, err := json.Marshal(&imagespecv1.Manifest{
			SchemaVersion: 2,
			MediaType:     imagespecv1.MediaTypeImageManifest,
			Config:        config,
			Layers:        []imagespecv1.Descriptor{layer},
		})
		require.NoError(t, err)
		return addBlob(imagespecv1.MediaTypeImageManifest, data)
	}

	// An image along with its attestation manifest, just like BuildKit
	// publishes them. Their blobs are copied by concurrent tasks.
	image := addManifest(
		addBlob(imagespecv1.MediaTypeImageConfig, []byte(`{"architecture":"amd64","os":"linux"}`)),
		addBlob(imagespecv1.MediaTypeImageLayerGzip, bytes.Repeat([]byte("k0s"), 32*1024)),
	)
	image.Platform = &imagespecv1.Platform{OS: "linux", Architecture: "amd64"}
	attestation := addManifest(
		addBlob(imagespecv1.MediaTypeImageConfig, []byte(`{"architecture":"unknown","os":"unknown"}`)),
		addBlob("application/vnd.in-toto+json", []byte(`{}`)),
	)
	attestation.Platform = &imagespecv1.Platform{OS: "unknown", Architecture: "unknown"}
	attestation.Annotations = map[string]string{
		"vnd.docker.reference.type":   "attestation-manifest",
		"vnd.docker.reference.digest": image.Digest.String(),
	}
	indexData, err := json.Marshal(&imagespecv1.Index{
		SchemaVersion: 2,
		MediaType:     imagespecv1.MediaTypeImageIndex,
		Manifests:     []imagespecv1.Descriptor{image, attestation},
	})
	require.NoError(t, err)
	index := addBlob(imagespecv1.MediaTypeImageIndex, indexData)

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/hello/{kind}/{ident}", func(w http.ResponseWriter, r *http.Request) {
		desc, found := blobs[digest.Digest(r.PathValue("ident"))]
		if !found {
			desc = blobs[index.Digest] // must be the tag then
		}

		w.Header().Set("Content-Type", desc.MediaType)
		w.Header().Set("Docker-Content-Digest", desc.Digest.String())
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(desc.Data))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	ref, err := reference.ParseNormalizedNamed(strings.TrimPrefix(server.URL, "http://") + "/hello:1980")
	require.NoError(t, err)

	for _, concurrency := range []uint{1, 3} {
		t.Run("concurrency "+strconv.FormatUint(uint64(concurrency), 10), func(t *testing.T) {
			log, _ := test.NewNullLogger()
			underTest := airgap.OCIArtifactsBundler{
				Log:                   log,
				InsecureRegistries:    airgap.PlainHTTPOCIRegistry,
				RegistriesConfigPaths: []string{filepath.Join(t.TempDir(), "config.json")},
				PlatformMatcher:       platforms.Only(*image.Platform),
				Concurrency:           concurrency,
			}

			// Fails in the middle of the image layer. All the
			// other blobs combined are too small to get there.
			var written int
			out := internalio.WriterFunc(func(p []byte) (int, error) {
				if written += len(p); written > 16*1024 {
					return 0, assert.AnError
				}
				return len(p), nil
			})

			err := underTest.Run(t.Context(), []reference.Named{ref}, out)

			t.Log("Error:", err)
			assert.ErrorContains(t, err, "failed to bundle "+ref.String()+": while storing blob ")
			assert.ErrorIsf(t, err, assert.AnError, "Expected the error that broke the bundle")
		})
	}
}
