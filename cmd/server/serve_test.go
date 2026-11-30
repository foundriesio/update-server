// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package main

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/alexflint/go-arg"
	"github.com/stretchr/testify/require"

	"github.com/foundriesio/update-server/context"
	"github.com/foundriesio/update-server/storage"
)

func TestServe(t *testing.T) {
	tmpDir := t.TempDir()
	common := CommonArgs{DataDir: tmpDir}
	fs, err := storage.NewFs(common.DataDir)
	require.NoError(t, err)
	require.NoError(t, fs.Auth.InitHmacSecret())
	require.NoError(t, fs.Tuf.InitTuf())
	authConfig := storage.AuthConfig{
		Type: "noauth",
	}
	require.NoError(t, fs.Auth.SaveAuthConfig(authConfig))
	apiAddress := ""
	gatewayAddress := ""
	wait := make(chan bool)
	server := ServeCmd{
		startedCb: func(apiAddr, gwAddr string) {
			apiAddress = apiAddr
			gatewayAddress = gwAddr
			wait <- true
		},
		UiAddr:      "127.0.0.1:0",
		GatewayAddr: "127.0.0.1:0",
	}

	log, err := context.InitLogger("debug")
	require.NoError(t, err)
	common.ctx = context.CtxWithLog(context.Background(), log)

	csr := CsrCmd{
		DnsName: "example.com",
		Factory: "example",
	}

	err = csr.Run(common)
	require.NoError(t, err)
	caKeyFile, caFile := createSelfSignedRoot(t, fs)
	sign := CsrSignCmd{
		CaKey:      caKeyFile,
		CaCert:     caFile,
		ExpiryDays: 10,
	}
	require.NoError(t, sign.Run(common))
	// create an empty ca file to make the server happy. no client will be able to handshake with it
	require.NoError(t, fs.Certs.WriteFile(storage.CertsCasPemFile, []byte{}))

	// Use an atomic for serveErr so errors from server.Run() can be saved while the test goroutine is reading it.
	var serveErr atomic.Value
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Run(common); err != nil {
			serveErr.Store(err)
			// Unblock main thread and check an error over there
			wait <- false
		}
	}()
	<-wait
	require.Nil(t, serveErr.Load())

	r, err := http.Get(fmt.Sprintf("http://%s/doesnotexist", apiAddress))
	require.NoError(t, err)
	defer r.Body.Close() //nolint:errcheck
	require.Equal(t, http.StatusNotFound, r.StatusCode)
	require.Len(t, r.Header.Get("X-Request-Id"), 12)

	r, err = http.Get(fmt.Sprintf("https://%s/doesnotexist", gatewayAddress))
	if err == nil {
		defer r.Body.Close() //nolint:errcheck
	}
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to verify certificate")

	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGINT))
	<-done
	require.Nil(t, serveErr.Load())
}

func TestParseTrustedProxies(t *testing.T) {
	ranges, err := parseTrustedProxies([]string{"35.191.0.0/16", "2001:db8::/32"})
	require.NoError(t, err)
	require.Len(t, ranges, 2)
	require.Equal(t, "35.191.0.0/16", ranges[0].String())
	require.Equal(t, "2001:db8::/32", ranges[1].String())

	ranges, err = parseTrustedProxies(nil)
	require.NoError(t, err)
	require.Empty(t, ranges)

	for _, bad := range []string{"35.191.19.245", "35.191.0.0/33", "lb.example.com"} {
		_, err = parseTrustedProxies([]string{"35.191.0.0/16", bad})
		require.ErrorContains(t, err, "--trusted-proxies", bad)
	}
}

func TestTrustedProxiesFromEnvironment(t *testing.T) {
	parse := func(args ...string) []string {
		t.Helper()
		var parsed CommonArgs
		p, err := arg.NewParser(arg.Config{}, &parsed)
		require.NoError(t, err)
		require.NoError(t, p.Parse(append([]string{"--datadir", "/data", "serve"}, args...)))
		return parsed.Serve.TrustedProxies
	}

	require.Empty(t, parse())

	t.Setenv("FIOSERVER_TRUSTED_PROXIES", "35.191.0.0/16,130.211.0.0/22")
	require.Equal(t, []string{"35.191.0.0/16", "130.211.0.0/22"}, parse())
	// The flag wins over the environment.
	require.Equal(t, []string{"10.1.0.0/16"}, parse("--trusted-proxies", "10.1.0.0/16"))

	t.Setenv("FIOSERVER_TRUSTED_PROXIES", "")
	require.Empty(t, parse())
}
