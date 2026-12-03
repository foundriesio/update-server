// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package gateway

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"time"

	"github.com/foundriesio/update-server/context"
	"github.com/foundriesio/update-server/server"
	storage "github.com/foundriesio/update-server/storage/gateway"
)

const serverName = "gateway-api"

func NewServer(ctx context.Context, db *storage.DbHandle, fs *storage.FsHandle, bindAddr string) (server.Server, error) {
	tlsCfg, err := loadTlsConfig(fs)
	if err != nil {
		return nil, fmt.Errorf("failed to load %s TLS config: %w", serverName, err)
	}
	strg, err := storage.NewStorage(db, fs)
	if err != nil {
		return nil, fmt.Errorf("failed to load %s storage: %w", serverName, err)
	}

	e := server.NewEchoServer()
	srv := server.NewServer(ctx, e, serverName, bindAddr, tlsCfg)

	_, port, err := net.SplitHostPort(bindAddr)
	if err != nil {
		return nil, fmt.Errorf("invalid bind address %q: %w", bindAddr, err)
	}
	url := "https://" + net.JoinHostPort(srv.GetDnsName(), port)

	RegisterHandlers(e, strg, url)
	return srv, nil
}

func loadTlsConfig(fs *storage.FsHandle) (*tls.Config, error) {
	caPool, err := loadCas(fs)
	if err != nil {
		return nil, fmt.Errorf("failed to load gateway cert: %w", err)
	}
	kp, err := loadTlsKeyPair(fs)
	if err != nil {
		return nil, fmt.Errorf("failed to load gateway key: %w", err)
	}

	leaf, err := x509.ParseCertificate(kp.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("failed to parse TLS certificate: %w", err)
	}
	if time.Now().After(leaf.NotAfter) {
		return nil, fmt.Errorf("TLS certificate expired on %s", leaf.NotAfter)
	}

	cfg := &tls.Config{
		Certificates: []tls.Certificate{kp},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    caPool,
	}
	applyTlsPolicy(cfg)
	return cfg, nil
}

// applyTlsPolicy limits the gateway to TLS 1.3 and to the key exchange groups
// below. The list is the strongest set every device client can negotiate:
//   - SecP384r1MLKEM1024, MLKEM1024: CNSA 2.0 (ML-KEM-1024) for clients that
//     offer them.
//   - X25519MLKEM768: not CNSA, but the only PQC group device OpenSSL 3.5
//     (aktualizr-lite) offers by default; without it those clients drop to
//     classical P-384.
//   - P-384: CNSA 1.0 fallback. The device Go clients (fioconfig, composectl,
//     dockerd) have no ML-KEM: Go 1.22 lacks it, and the Go 1.26 builds embed
//     tlsmlkem=0 and tlssecpmlkem=0 in their GODEBUG defaults. This is what
//     keeps the gateway from being PQC-only.
//
// Go picks among them by its own preference order; this list only restricts
// the set.
func applyTlsPolicy(cfg *tls.Config) {
	cfg.MinVersion = tls.VersionTLS13
	cfg.CurvePreferences = []tls.CurveID{tls.SecP384r1MLKEM1024, tls.MLKEM1024, tls.X25519MLKEM768, tls.CurveP384}
}

func loadCas(fs *storage.FsHandle) (*x509.CertPool, error) {
	bytes, err := fs.Certs.ReadFile(storage.CertsCasPemFile)
	if err != nil {
		return nil, fmt.Errorf("unable to read CAs file: %w", err)
	}

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(bytes)
	return caPool, nil
}

func loadTlsKeyPair(fs *storage.FsHandle) (tls.Certificate, error) {
	certPem, err := fs.Certs.ReadFile(storage.CertsTlsPemFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPem, err := fs.Certs.ReadFile(storage.CertsTlsKeyFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(certPem, keyPem)
}
