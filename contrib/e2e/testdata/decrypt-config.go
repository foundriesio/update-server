// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package main

import (
	"crypto/x509"
	"encoding/base64"
	"io"
	"log"
	"os"

	ecies "github.com/foundriesio/go-ecies"
	"github.com/foundriesio/update-server/storage"
)

func main() {
	key, err := storage.LoadPemFile(os.Args[1], x509.ParseECPrivateKey)
	if err != nil {
		log.Fatal(err)
	}
	ciphertext, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, os.Stdin))
	if err != nil {
		log.Fatal(err)
	}
	plaintext, err := ecies.Decrypt(ecies.ImportECDSA(key), ciphertext, nil, nil)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := os.Stdout.Write(plaintext); err != nil {
		log.Fatal(err)
	}
}
