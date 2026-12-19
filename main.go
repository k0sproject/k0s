// SPDX-FileCopyrightText: 2022 k0s authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"os"
	"path"
	"strings"

	"github.com/k0sproject/k0s/cmd"
	"github.com/k0sproject/k0s/internal/k0scontext"
	internallog "github.com/k0sproject/k0s/internal/pkg/log"
	"github.com/k0sproject/k0s/internal/supervised"
	"github.com/k0sproject/k0s/internal/supervisor"
	"github.com/k0sproject/k0s/pkg/component/worker/containerd"
)

//go:generate make codegen

var loggingBackend, shutdownLogging = internallog.InitLogging()

func main() {
	supervisor.TerminationHelperHook()
	containerd.DumpContainerAppArmorDefaultProfileHook()

	ctx := context.Background()
	if loggingBackend != nil {
		ctx = k0scontext.WithValue(ctx, loggingBackend)
		loggingBackend = nil
	}
	ctx, _ = k0scontext.ShutdownContext(ctx)

	if err := run(ctx); err != nil {
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	defer shutdownLogging()

	// Make embedded commands work through symlinks such as /usr/local/bin/kubectl (or k0s-kubectl)
	progN := strings.TrimPrefix(path.Base(os.Args[0]), "k0s-")
	switch progN {
	case "kubectl", "ctr":
		os.Args = append([]string{"k0s", progN}, os.Args[1:]...)
	}

	return supervised.Run(ctx, cmd.NewRootCmd())
}
