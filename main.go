// Temporary Build Servers orders a server when a build waits, and deletes it afterwards: an extension of Servera.
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/app"
	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
	"github.com/servera-build/extension-temporary-build-servers/internal/hetzner"
	"github.com/servera-build/extension-temporary-build-servers/internal/lightsail"
	"github.com/servera-build/extension-temporary-build-servers/internal/servera"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	debug.SetMemoryLimit(48 << 20)
	api, err := servera.FromEnv()
	if err == nil {
		var clouds []cloud.Provider
		if token := os.Getenv("HETZNER_TOKEN"); token != "" {
			clouds = append(clouds, hetzner.New(token))
		}
		if id := os.Getenv("AWS_ACCESS_KEY_ID"); id != "" {
			clouds = append(clouds, lightsail.New(id, os.Getenv("AWS_SECRET_ACCESS_KEY")))
		}
		err = app.New(api, clouds, filepath.Join(cmp.Or(os.Getenv("DATA_DIR"), "/data"), "choice.json"), time.Now).Run(ctx)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("Temporary Build Servers stopped", "error", err)
		os.Exit(1)
	}
}
