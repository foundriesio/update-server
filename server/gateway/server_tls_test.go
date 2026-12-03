// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package gateway

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testServerCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "gateway"},
		DNSNames:     []string{"gateway"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func handshake(t *testing.T, client *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	srvCfg := &tls.Config{Certificates: []tls.Certificate{testServerCert(t)}}
	applyTlsPolicy(srvCfg)
	client.InsecureSkipVerify = true // only key exchange is under test

	// TCP rather than net.Pipe: a HelloRetryRequest has both ends write at
	// once, which deadlocks on an unbuffered pipe.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close() //nolint:errcheck
	done := make(chan struct{})
	go func() {
		defer close(done)
		s, err := ln.Accept()
		if err != nil {
			return
		}
		defer s.Close() //nolint:errcheck
		_ = tls.Server(s, srvCfg).Handshake()
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	cli := tls.Client(c, client)
	err = cli.Handshake()
	c.Close() //nolint:errcheck
	<-done
	return cli.ConnectionState(), err
}

func TestTlsPolicy(t *testing.T) {
	curves := func(ids ...tls.CurveID) *tls.Config { return &tls.Config{CurvePreferences: ids} }
	tests := []struct {
		name   string
		client *tls.Config
		group  tls.CurveID
		fail   bool
	}{
		{"go client defaults", &tls.Config{}, tls.X25519MLKEM768, false},
		{"secp384r1mlkem1024", curves(tls.SecP384r1MLKEM1024), tls.SecP384r1MLKEM1024, false},
		{"mlkem1024", curves(tls.MLKEM1024), tls.MLKEM1024, false},
		{"x25519mlkem768 with classical fallbacks", curves(tls.X25519MLKEM768, tls.X25519, tls.CurveP256), tls.X25519MLKEM768, false},
		{"classical clients fall back to p384", curves(tls.X25519, tls.CurveP256, tls.CurveP384), tls.CurveP384, false},
		{"rejects x25519", curves(tls.X25519), 0, true},
		{"rejects p256", curves(tls.CurveP256), 0, true},
		{"rejects p521", curves(tls.CurveP521), 0, true},
		{"rejects secp256r1mlkem768", curves(tls.SecP256r1MLKEM768), 0, true},
		{"rejects tls12", &tls.Config{MaxVersion: tls.VersionTLS12}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, err := handshake(t, tt.client)
			if tt.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.group, state.CurveID)
		})
	}
}
