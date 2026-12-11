// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

// Helpers around OCI images used in the integration tests.
package ociimages

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
)

const (
	// The nginx HTTP server.
	//
	// renovate: versioning=regex:^(?<major>\d+)\.(?<minor>\d+)\.(?<patch>\d+)-alpine(?<build>\d+)\.(?<revision>\d+)$
<<<<<<< HEAD
	Nginx = "docker.io/library/nginx:1.31.8-alpine3.24@sha256:fed7e14be83cbd2661a75cdc5b872d936cf155d46c327084d30b8df19ae88d72"
||||||| parent of 4e62118 (Bump docker.io/library/nginx Docker tag to v1.31.11-alpine3.24)
	Nginx = "docker.io/library/nginx:1.31.10-alpine3.24@sha256:7fc0fb4af7bf006aeb31aea88069976060f8f0a0a86b667126742cc17f4e31ae"
=======
	Nginx = "docker.io/library/nginx:1.31.11-alpine3.24@sha256:05bbdd396baa23e1a0d84ea5d8794b5fc2ff3f1039570159041fd859d7fec96e"
>>>>>>> 4e62118 (Bump docker.io/library/nginx Docker tag to v1.31.11-alpine3.24)
)

// Returns the default Alpine image to be used.
func Alpine(ctx context.Context) (string, error) {
	return makefileVariable(ctx, "embedded-bins", "alpine_image")
}

// Returns the sonobuoy image to run the Kubernetes conformance tests.
func Sonobuoy(ctx context.Context) (string, error) {
	return makefileVariable(ctx, "inttest", "sonobuoy_image")
}

// Queries a variable from the Makefile.variables file in the given directory
// via vars.sh.
func makefileVariable(ctx context.Context, from, name string) (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("failed to determine the source file location")
	}

	repoRoot := filepath.Join(filepath.Dir(file), "..", "..", "..")
	cmd := exec.CommandContext(ctx, filepath.Join(repoRoot, "vars.sh"), "FROM="+from, name)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to query Makefile variable %s: %w", name, err)
	}

	value, _, _ := bytes.Cut(out, []byte{'\n'})
	if len(value) < 1 {
		return "", fmt.Errorf("makefile variable %s is empty", name)
	}

	return string(value), nil
}
