// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/foundriesio/update-server/notifications"
	"github.com/foundriesio/update-server/server"
	"github.com/foundriesio/update-server/server/gateway"
	"github.com/foundriesio/update-server/server/ui"
	"github.com/foundriesio/update-server/storage"
)

type ServeCmd struct {
	startedCb func(uiAddress, gatewayAddress string)

	UiAddr         string   `default:":8080"`
	GatewayAddr    string   `default:":8443"`
	TrustedProxies []string `arg:"--trusted-proxies,env:FIOSERVER_TRUSTED_PROXIES" help:"CIDR ranges of reverse proxies on public addresses whose X-Forwarded-Proto the UI trusts"`
}

func parseTrustedProxies(cidrs []string) ([]*net.IPNet, error) {
	ranges := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("invalid --trusted-proxies entry: %w", err)
		}
		ranges = append(ranges, ipNet)
	}
	return ranges, nil
}

func (c *ServeCmd) Run(args CommonArgs) error {
	trustedProxies, err := parseTrustedProxies(c.TrustedProxies)
	if err != nil {
		return err
	}
	cfg, err := notifications.Load(filepath.Join(args.DataDir, "notifications.json"))
	if err != nil {
		return fmt.Errorf("failed to load notifications: %w", err)
	}
	fs, err := storage.NewFs(args.DataDir)
	if err != nil {
		return fmt.Errorf("failed to load filesystem: %w", err)
	}
	if err := fs.Tuf.LoadTuf(); err != nil {
		return fmt.Errorf("failed to load TUF (run tuf-init first): %w", err)
	}
	db, err := storage.NewDb(fs.Config.DbFile())
	if err != nil {
		return fmt.Errorf("failed to load database: %w", err)
	}
	defer db.Close() //nolint:errcheck
	for _, endpoint := range cfg.Endpoints {
		if endpoint.Disabled {
			continue
		}
		dispatcher, err := notifications.New(cfg)
		if err != nil {
			return fmt.Errorf("failed to initialize notifications: %w", err)
		}
		fs.Notifications = dispatcher
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			dispatcher.Shutdown(ctx)
		}()
		break
	}
	uiServer, err := ui.NewServer(args.ctx, db, fs, c.UiAddr, c.GatewayAddr, trustedProxies)
	if err != nil {
		return err
	}
	gtwServer, err := gateway.NewServer(args.ctx, db, fs, c.GatewayAddr)
	if err != nil {
		return err
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(quit)
	quitErr := make(chan error, 2)
	uiServer.Start(quitErr)
	gtwServer.Start(quitErr)

	if c.startedCb != nil {
		// Testing code, see serve_test.go
		time.Sleep(time.Millisecond * 2)
		c.startedCb(uiServer.GetAddress(), gtwServer.GetAddress())
	}

	select {
	case err = <-quitErr:
	case <-quit:
	case <-args.ctx.Done():
	}

	var wg sync.WaitGroup
	wg.Add(2)
	for _, srv := range []server.Server{uiServer, gtwServer} {
		go func() {
			srv.Shutdown(time.Minute)
			wg.Done()
		}()
	}
	wg.Wait()

	return err
}
