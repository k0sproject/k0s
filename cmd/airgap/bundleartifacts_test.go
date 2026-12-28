// SPDX-FileCopyrightText: 2024 k0s authors
// SPDX-License-Identifier: Apache-2.0

package airgap

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	internalio "github.com/k0sproject/k0s/internal/io"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
	imagespecv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"

	"github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBundleArtifactsCmd_RejectsCertificate(t *testing.T) {
	t.Parallel()

	log := logrus.New()
	log.Out = io.Discard
	var stderr strings.Builder

	registry := startFakeRegistry(t, false)

	underTest := newAirgapBundleArtifactsCmd(log, nil)
	underTest.SetIn(strings.NewReader(path.Join(registry, "hello:1980")))
	underTest.SetOut(internalio.WriterFunc(func(d []byte) (int, error) {
		assert.Fail(t, "Expected no writes to standard output", "Written: %s", d)
		return 0, assert.AnError
	}))
	underTest.SetErr(&stderr)

	err := underTest.Execute()

	expected := "tls: failed to verify certificate: x509: certificate signed by unknown authority"
	assert.ErrorContains(t, err, registry)
	assert.ErrorContains(t, err, expected)
	assert.Contains(t, stderr.String(), expected)
}

func TestBundleArtifactsCmd_WithPlatforms(t *testing.T) {
	log := logrus.New()
	log.Out = io.Discard

	for _, insecureRegistriesFlag := range []string{"skip-tls-verify", "plain-http"} {
		t.Run(insecureRegistriesFlag, func(t *testing.T) {
			registry := startFakeRegistry(t, insecureRegistriesFlag == "plain-http")
			ref := registry + "/hello:1980"

			// Need to rewrite the artifact name to get reproducible output.
			rewriteBundleRef := func(sourceRef reference.Named) (targetRef reference.Named) {
				if sourceRef.String() == ref {
					targetRef, err := reference.ParseNamed("registry.example.com/hello:1980")
					if assert.NoError(t, err) {
						return targetRef
					}
				}
				return sourceRef
			}

			for platform, digest := range map[string]string{
				"linux/amd64":  "7c7a6255a6bdf5ae9cb5e717852a34180b124dc15ba29e1f922459613c206e68",
				"linux/arm64":  "ae78a79237689e234ba5272130a9739ae64fe9df349aee363b4491fd98cb5cf1",
				"linux/arm/v7": "44e355bbfb4c874b28aa6e6773481d2f64bc03d37aa793a988209a6bd5911a6d",
			} {
				t.Run(platform, func(t *testing.T) {
					hasher := sha256.New()
					underTest := newAirgapBundleArtifactsCmd(log, rewriteBundleRef)
					underTest.SetArgs([]string{
						"--insecure-registries", insecureRegistriesFlag,
						"--platform", platform,
						"--concurrency", "1", // reproducible output
						ref,
					})
					underTest.SetIn(iotest.ErrReader(errors.New("unexpected read from standard input")))
					underTest.SetOut(hasher)
					underTest.SetErr(internalio.WriterFunc(func(d []byte) (int, error) {
						assert.Fail(t, "Expected no writes to standard error", "Written: %s", d)
						return 0, assert.AnError
					}))

					require.NoError(t, underTest.Execute())
					assert.Equal(t, digest, hex.EncodeToString(hasher.Sum(nil)))
				})
			}
		})
	}
}

func TestBundleArtifactsCmd_TagHandling(t *testing.T) {
	registry := startFakeRegistry(t, true)

	// The tag hello:1980 resolves to a multi-platform image index on the
	// registry, but the reference pins the linux/amd64 image manifest below it.
	const pinned digest.Digest = "sha256:c259653916b1fea8bd000584e1f47499512acffd0c0db6e208bdaf4b644b33d6"
	ref := registry + "/hello:1980@" + pinned.String()

	assertSingleWarning := func(t *testing.T, logs *test.Hook, ref, message string) {
		var seen bool
		for _, entry := range logs.AllEntries() {
			if entry.Level < logrus.InfoLevel {
				if assert.False(t, seen, "More than one error message below info") {
					seen = true
					assert.Equal(t, logrus.WarnLevel, entry.Level)
					if name := entry.Data["name"]; assert.NotEmpty(t, name) {
						assert.Equal(t, ref, fmt.Sprint(name))
					}
					assert.Equal(t, message, entry.Message)
				}
			}
		}
		assert.True(t, seen, "No warning log detected")
	}

	assertBundled := func(t *testing.T, bundle io.Reader, dgst digest.Digest, names ...string) {
		var index imagespecv1.Index
		tarReader := tar.NewReader(bundle)
		for {
			header, err := tarReader.Next()
			require.NoError(t, err, "Bundle doesn't contain an image index")
			if header.Name == imagespecv1.ImageIndexFile {
				require.NoError(t, json.NewDecoder(tarReader).Decode(&index))
				break
			}
		}

		var bundled []string
		for _, manifest := range index.Manifests {
			assert.Equal(t, dgst, manifest.Digest, "Bundled something else than the expected digest")
			bundled = append(bundled, manifest.Annotations[imagespecv1.AnnotationRefName])
		}
		assert.Equal(t, names, bundled)
	}

	t.Run("bundles the digest and warns about a mismatch", func(t *testing.T) {
		log, logs := test.NewNullLogger()
		var bundle bytes.Buffer
		underTest := newAirgapBundleArtifactsCmd(log, nil)
		underTest.SetArgs([]string{
			"--insecure-registries", "plain-http",
			"--platform", "linux/amd64",
			ref,
		})
		underTest.SetIn(iotest.ErrReader(errors.New("unexpected read from standard input")))
		underTest.SetOut(&bundle)
		underTest.SetErr(internalio.WriterFunc(func(d []byte) (int, error) {
			assert.Fail(t, "Expected no writes to standard error", "Written: %s", d)
			return 0, assert.AnError
		}))

		require.NoError(t, underTest.Execute())

		assertSingleWarning(t, logs, ref, "Tag resolves to a different digest"+
			": sha256:9a280cc46a419001ca991d52ba03c12683d5997fbcda0fd6aa6dda4a21a87884")
		assertBundled(t, &bundle, pinned,
			registry+"/hello:1980@"+pinned.String(),
			registry+"/hello:1980",
			registry+"/hello@"+pinned.String(),
		)
	})

	t.Run("fails if matching tags are required but tag resolves differently", func(t *testing.T) {
		log, _ := test.NewNullLogger()
		var stderr strings.Builder
		underTest := newAirgapBundleArtifactsCmd(log, nil)
		underTest.SetArgs([]string{
			"--insecure-registries", "plain-http",
			"--platform", "linux/amd64",
			"--require-matching-tags",
			ref,
		})
		underTest.SetIn(iotest.ErrReader(errors.New("unexpected read from standard input")))
		underTest.SetOut(internalio.WriterFunc(func(d []byte) (int, error) {
			assert.Fail(t, "Expected no writes to standard output", "Written: %s", d)
			return 0, assert.AnError
		}))
		underTest.SetErr(&stderr)

		err := underTest.Execute()

		expected := "failed to bundle " + ref + ": mismatched digest for tag" +
			": sha256:9a280cc46a419001ca991d52ba03c12683d5997fbcda0fd6aa6dda4a21a87884"
		assert.EqualError(t, err, expected)
		assert.Equal(t, "Error: "+expected+"\n", stderr.String())
	})

	// The reference pins a digest that exists on the registry, but the tag doesn't.
	ref = registry + "/hello:nonexistent@" + pinned.String()

	t.Run("bundles the digest and warns about a missing tag", func(t *testing.T) {
		log, logs := test.NewNullLogger()
		var bundle bytes.Buffer
		underTest := newAirgapBundleArtifactsCmd(log, nil)
		underTest.SetArgs([]string{
			"--insecure-registries", "plain-http",
			"--platform", "linux/amd64",
			ref,
		})
		underTest.SetIn(iotest.ErrReader(errors.New("unexpected read from standard input")))
		underTest.SetOut(&bundle)
		underTest.SetErr(internalio.WriterFunc(func(d []byte) (int, error) {
			assert.Fail(t, "Expected no writes to standard error", "Written: %s", d)
			return 0, assert.AnError
		}))

		require.NoError(t, underTest.Execute())

		assertSingleWarning(t, logs, ref, "Tag not found")
		assertBundled(t, &bundle, pinned,
			registry+"/hello:nonexistent@"+pinned.String(),
			registry+"/hello:nonexistent",
			registry+"/hello@"+pinned.String(),
		)
	})

	t.Run("fails if matching tags are required and tag is missing", func(t *testing.T) {
		log, _ := test.NewNullLogger()
		var stderr strings.Builder
		underTest := newAirgapBundleArtifactsCmd(log, nil)
		underTest.SetArgs([]string{
			"--insecure-registries", "plain-http",
			"--platform", "linux/amd64",
			"--require-matching-tags",
			ref,
		})
		underTest.SetIn(iotest.ErrReader(errors.New("unexpected read from standard input")))
		underTest.SetOut(internalio.WriterFunc(func(d []byte) (int, error) {
			assert.Fail(t, "Expected no writes to standard output", "Written: %s", d)
			return 0, assert.AnError
		}))
		underTest.SetErr(&stderr)

		err := underTest.Execute()

		expected := "failed to bundle " + ref + ": tag not found"
		assert.EqualError(t, err, expected)
		assert.Equal(t, "Error: "+expected+"\n", stderr.String())
	})
}

func TestBundleArtifactsCmd_RetriesFailedRequests(t *testing.T) {
	t.Run("after an error response", func(t *testing.T) {
		warning := testBundleArtifactsCmdRetry(t, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		if warning != nil {
			assert.Equal(t, http.StatusServiceUnavailable, warning.Data["status"])
		}
	})

	t.Run("after a broken connection", func(t *testing.T) {
		warning := testBundleArtifactsCmdRetry(t, func(w http.ResponseWriter) {
			// Hang up in the middle of the response headers.
			conn, _, err := http.NewResponseController(w).Hijack()
			if assert.NoError(t, err) {
				_, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n")
				assert.NoError(t, err)
				assert.NoError(t, conn.Close())
			}
		})
		if warning != nil {
			err, _ := warning.Data[logrus.ErrorKey].(error)
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		}
	})
}

// Bundles an artifact from a registry whose very first request gets failed,
// and returns the warning that is expected to be logged about it.
func testBundleArtifactsCmdRetry(t *testing.T, fail func(http.ResponseWriter)) *logrus.Entry {
	var failed atomic.Bool
	registry := fakeRegistry{
		plainHTTP: true,
		middleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failed.CompareAndSwap(false, true) {
					fail(w)
					return
				}
				next.ServeHTTP(w, r)
			})
		},
	}.start(t)

	log, logs := test.NewNullLogger()
	underTest := newAirgapBundleArtifactsCmd(log, nil)
	underTest.SetArgs([]string{
		"--insecure-registries", "plain-http",
		"--platform", "linux/amd64",
		registry + "/hello:1980",
	})
	underTest.SetIn(iotest.ErrReader(errors.New("unexpected read from standard input")))
	underTest.SetOut(io.Discard)
	underTest.SetErr(internalio.WriterFunc(func(d []byte) (int, error) {
		assert.Fail(t, "Expected no writes to standard error", "Written: %s", d)
		return 0, assert.AnError
	}))

	require.NoError(t, underTest.Execute())
	assert.True(t, failed.Load(), "Expected the registry to have failed a request")

	var warnings []*logrus.Entry
	for _, entry := range logs.AllEntries() {
		if entry.Level < logrus.InfoLevel {
			warnings = append(warnings, entry)
		}
	}
	if !assert.Len(t, warnings, 1, "Expected a single warning about the failed request") {
		return nil
	}

	assert.Contains(t, warnings[0].Message, "Request failed, retrying in ")
	assert.Equal(t, registry+"/hello:1980", fmt.Sprint(warnings[0].Data["name"]))
	assert.Equal(t, registry, warnings[0].Data["host"])
	return warnings[0]
}

func startFakeRegistry(t *testing.T, plainHTTP bool) string {
	return fakeRegistry{plainHTTP: plainHTTP}.start(t)
}

type fakeRegistry struct {
	plainHTTP bool

	// Wraps the registry's HTTP handler if set.
	middleware func(http.Handler) http.Handler
}

func (f fakeRegistry) start(t *testing.T) string {
	manifests := make(map[string]digest.Digest)
	var contentTypes map[digest.Digest]string
	if data, err := os.ReadFile(filepath.Join("testdata", "oci-layout", imagespecv1.ImageIndexFile)); assert.NoError(t, err) {
		var index imagespecv1.Index
		require.NoError(t, json.Unmarshal(data, &index))
		for _, manifest := range index.Manifests {
			name := manifest.Annotations[imagespecv1.AnnotationRefName]
			if name != "" {
				manifests[name] = manifest.Digest
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join("testdata", "oci-layout", "content-types.json")); assert.NoError(t, err) {
		require.NoError(t, json.Unmarshal(data, &contentTypes))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/{name}/{kind}/{ident}", func(w http.ResponseWriter, r *http.Request) {
		var dgst digest.Digest
		switch r.PathValue("kind") {
		case "manifests":
			var found bool
			name := r.PathValue("name") + ":" + r.PathValue("ident")
			if dgst, found = manifests[name]; found {
				break
			}
			fallthrough
		case "blobs":
			dgst = digest.Digest(r.PathValue("ident"))
			if err := dgst.Validate(); err == nil {
				break
			}
			fallthrough
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}

		w.Header().Set("Content-Type", contentTypes[dgst])
		w.Header().Set("Docker-Content-Digest", dgst.String())
		path := filepath.Join("testdata", "oci-layout", "blobs", dgst.Algorithm().String(), dgst.Hex())
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			assert.NoError(t, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		_, err = w.Write(data)
		assert.NoError(t, err)
	})

	registry := http.Handler(mux)
	if f.middleware != nil {
		registry = f.middleware(registry)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Log(r.Proto, r.Method, r.RequestURI)
		registry.ServeHTTP(w, r)
	})

	var server *httptest.Server
	if f.plainHTTP {
		server = httptest.NewServer(handler)
	} else {
		server = httptest.NewTLSServer(handler)
	}
	t.Cleanup(server.Close)

	url, err := url.Parse(server.URL)
	require.NoError(t, err)
	return path.Join(url.Host, url.Path)
}
