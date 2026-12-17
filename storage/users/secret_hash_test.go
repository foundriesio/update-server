// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package users

import (
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHashSecretIsSha384(t *testing.T) {
	s := Storage{hmacSecret: []byte("secret")}
	hashed, err := s.hashSecret(rand.Text())
	require.NoError(t, err)
	require.Len(t, hashed, 96)
}
