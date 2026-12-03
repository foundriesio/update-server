// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package storage

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/foundriesio/update-server/storage/tuf"
	"github.com/secure-systems-lab/go-securesystemslib/cjson"
	"github.com/stretchr/testify/require"
)

// newTufTestFs returns an initialized filesystem with an HMAC secret set up,
// ready for TUF operations.
func newTufTestFs(t *testing.T) *FsHandle {
	t.Helper()
	fs, err := NewFs(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(fs.Close)
	require.NoError(t, fs.Auth.InitHmacSecret())
	return fs
}

func TestInitTuf(t *testing.T) {
	fs := newTufTestFs(t)
	require.False(t, fs.Tuf.isInitialized())

	require.NoError(t, fs.Tuf.InitTuf())
	require.True(t, fs.Tuf.isInitialized())

	// All four role key files exist with secure permissions.
	for _, role := range tufRoles {
		info, err := fs.Tuf.root.Stat(fs.Tuf.keyPath(role))
		require.NoError(t, err, "key for role %s", role)
		require.Equal(t, secureFileAccess, info.Mode().Perm())
	}

	// An initial v1 root metadata file exists.
	_, err := os.Stat(filepath.Join(fs.Config.TufDir(), "1.root.json"))
	require.NoError(t, err)
}

func TestInitTufFailsWhenAlreadyInitialized(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())
	require.ErrorIs(t, fs.Tuf.InitTuf(), ErrTufAlreadyInitialized)
}

func TestInitTufRequiresHmacSecret(t *testing.T) {
	fs, err := NewFs(t.TempDir())
	require.NoError(t, err)
	require.Error(t, fs.Tuf.InitTuf())
	require.False(t, fs.Tuf.isInitialized())
}

func TestKeysAreEncryptedOnDisk(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())

	roots, err := fs.Tuf.GetRoots()
	require.NoError(t, err)
	require.Len(t, roots, 1)

	// The raw key file must not contain any of the public key hex (which would
	// indicate the AtsKey JSON was stored unencrypted).
	raw, err := fs.Tuf.root.ReadFile(fs.Tuf.keyPath(tuf.RoleRoot))
	require.NoError(t, err)
	for _, key := range roots[0].Signed.Keys {
		require.NotContains(t, string(raw), key.KeyValue.Public)
	}
	require.NotContains(t, string(raw), "keytype")
}

func TestLoadTufNotInitialized(t *testing.T) {
	fs := newTufTestFs(t)
	require.ErrorIs(t, fs.Tuf.LoadTuf(), ErrTufNotInitialized)
}

func TestLoadTuf(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())
	require.NoError(t, fs.Tuf.LoadTuf())

	require.Len(t, fs.Tuf.signers, len(tufRoles))

	roots, err := fs.Tuf.GetRoots()
	require.NoError(t, err)
	root := roots[0]

	// Each loaded signer must match the key id recorded in root metadata.
	for _, role := range tufRoles {
		signer := fs.Tuf.signers[role]
		require.NotNil(t, signer, "role %s", role)
		rr := root.Signed.Roles[role]
		require.NotNil(t, rr)
		require.Equal(t, []string{signer.Id}, rr.KeyIDs)
		require.Equal(t, 1, rr.Threshold)
	}
}

func TestGetRoots(t *testing.T) {
	fs := newTufTestFs(t)
	before := time.Now().UTC()
	require.NoError(t, fs.Tuf.InitTuf())

	roots, err := fs.Tuf.GetRoots()
	require.NoError(t, err)
	require.Len(t, roots, 1)

	root := roots[0]
	require.Equal(t, "Root", root.Signed.Type)
	require.Equal(t, 1, root.Signed.Version)
	require.False(t, root.Signed.ConsistentSnapshot)
	require.Len(t, root.Signed.Keys, len(tufRoles))
	require.Len(t, root.Signed.Roles, len(tufRoles))

	// Root should expire roughly 20 years out (matching RootExpiration).
	expectedExpiry := before.Add(fs.Tuf.RootExpiration)
	require.WithinDuration(t, expectedExpiry, root.Signed.Expires, time.Minute)

	// Exactly one signature, by the root key, and it must verify.
	require.Len(t, root.Signatures, 1)
	sig := root.Signatures[0]
	require.Equal(t, tuf.SigEd25519, sig.Method)

	pubHex := root.Signed.Keys[sig.KeyID].KeyValue.Public
	require.NotEmpty(t, pubHex)
	pub, err := hex.DecodeString(pubHex)
	require.NoError(t, err)

	msg, err := cjson.EncodeCanonical(root.Signed)
	require.NoError(t, err)
	require.True(t, ed25519.Verify(ed25519.PublicKey(pub), msg, sig.Signature),
		"root signature must verify against canonical signed payload")
}

func TestGetRootsEmpty(t *testing.T) {
	fs := newTufTestFs(t)
	roots, err := fs.Tuf.GetRoots()
	require.NoError(t, err)
	require.Empty(t, roots)
}

func TestRootMetaJSONFormat(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())

	content, err := os.ReadFile(filepath.Join(fs.Config.TufDir(), "1.root.json"))
	require.NoError(t, err)

	// Sanity check the on-disk shape matches the foundries/ota-tuf format.
	var generic struct {
		Signatures []json.RawMessage `json:"signatures"`
		Signed     struct {
			Type  string `json:"_type"`
			Roles map[string]struct {
				Threshold int `json:"threshold"`
			} `json:"roles"`
		} `json:"signed"`
	}
	require.NoError(t, json.Unmarshal(content, &generic))
	require.Equal(t, "Root", generic.Signed.Type)
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		_, ok := generic.Signed.Roles[role]
		require.True(t, ok, "missing role %s", role)
	}
	require.Contains(t, string(content), "\"keytype\": \"ED25519\"")
}

// requireValidDefaultMeta asserts the default metadata is signed by the
// latest root's role keys, expires with it, and chains by hash.
func requireValidDefaultMeta(t *testing.T, fs *FsHandle) {
	t.Helper()
	roots, err := fs.Tuf.GetRoots()
	require.NoError(t, err)
	root := roots[len(roots)-1]

	read := func(name string, v any) []byte {
		raw, err := os.ReadFile(filepath.Join(fs.Config.TufDir(), tufDefaultDir, name))
		require.NoError(t, err, name)
		require.NoError(t, json.Unmarshal(raw, v), name)
		return raw
	}
	verify := func(role tuf.RoleName, sigs []tuf.Signature, signed any) {
		require.Len(t, sigs, 1, role)
		require.Equal(t, []string{sigs[0].KeyID}, root.Signed.Roles[role].KeyIDs, role)
		pub, err := hex.DecodeString(root.Signed.Keys[sigs[0].KeyID].KeyValue.Public)
		require.NoError(t, err)
		msg, err := cjson.EncodeCanonical(signed)
		require.NoError(t, err)
		require.True(t, ed25519.Verify(ed25519.PublicKey(pub), msg, sigs[0].Signature), role)
	}
	requireRef := func(item tuf.MetaItem, raw []byte, version int) {
		sum := sha256.Sum256(raw)
		require.Equal(t, version, item.Version)
		require.Equal(t, int64(len(raw)), item.Length)
		require.Equal(t, tuf.HexBytes(sum[:]), item.Hashes["sha256"])
	}

	var targets tuf.AtsTufTargets
	targetsRaw := read(TufTargetsFile, &targets)
	verify(tuf.RoleTargets, targets.Signatures, targets.Signed)
	require.Equal(t, "Targets", targets.Signed.Type)
	require.Equal(t, 1, targets.Signed.Version)
	require.Empty(t, targets.Signed.Targets)
	require.True(t, root.Signed.Expires.Equal(targets.Signed.Expires))
	require.Contains(t, string(targetsRaw), `"targets":{}`, "targets must serialize as an object, not null")

	var ss tuf.AtsTufSnapshot
	ssRaw := read(TufSnapshotFile, &ss)
	verify(tuf.RoleSnapshot, ss.Signatures, ss.Signed)
	require.Equal(t, 1, ss.Signed.Version)
	require.True(t, root.Signed.Expires.Equal(ss.Signed.Expires))
	requireRef(ss.Signed.Meta[TufTargetsFile], targetsRaw, 1)

	var ts tuf.AtsTufTimestamp
	read(TufTimestampFile, &ts)
	verify(tuf.RoleTimestamp, ts.Signatures, ts.Signed)
	require.Equal(t, 1000, ts.Signed.Version)
	require.True(t, root.Signed.Expires.Equal(ts.Signed.Expires))
	requireRef(ts.Signed.Meta[TufSnapshotFile], ssRaw, 1)
}

func TestInitTufDefaultMeta(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())
	requireValidDefaultMeta(t, fs)
}

func TestTufWriteMeta(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())
	dest := filepath.Join(t.TempDir(), "tuf")
	require.NoError(t, fs.Tuf.WriteMeta(dest, []byte("targets"), []byte("snapshot"), []byte("timestamp")))
	for name, want := range map[string]string{
		TufTargetsFile: "targets", TufSnapshotFile: "snapshot", TufTimestampFile: "timestamp",
	} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		require.NoError(t, err)
		require.Equal(t, want, string(got))
	}
	srcInfo, err := fs.Tuf.root.Stat("1.root.json")
	require.NoError(t, err)
	dstInfo, err := os.Stat(filepath.Join(dest, "1.root.json"))
	require.NoError(t, err)
	require.True(t, os.SameFile(srcInfo, dstInfo))
}

func TestTufRootLifecycle(t *testing.T) {
	fs := newTufTestFs(t)
	_, err := fs.Tuf.ReadRoot(0)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = fs.Tuf.ReadDefaultMeta(TufTargetsFile)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, fs.Tuf.InitTuf())
	for _, name := range []string{"1.root.json", TufTargetsFile, TufSnapshotFile, TufTimestampFile} {
		content, err := fs.Tuf.ReadDefaultMeta(name)
		require.NoError(t, err)
		require.True(t, json.Valid([]byte(content)))
	}
	fs.Close()
	_, err = fs.Tuf.ReadRoot(1)
	require.Error(t, err)
	_, err = fs.Tuf.GetRoots()
	require.Error(t, err)
}

func TestTufRejectRootEscape(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "outside.root.json")
	require.NoError(t, os.WriteFile(sentinel, []byte("keep"), defaultFileAccess))
	require.NoError(t, os.Symlink(sentinel, filepath.Join(fs.Config.TufDir(), "2.root.json")))
	_, err := fs.Tuf.ReadRoot(2)
	require.Error(t, err)
	_, err = fs.Tuf.GetRoots()
	require.Error(t, err)
	for _, name := range []string{sentinel, "../../outside.root.json", "../keys/root.key"} {
		_, err := fs.Tuf.ReadDefaultMeta(name)
		require.Error(t, err)
	}
	keyPath := fs.Tuf.keyPath(tuf.RoleTargets)
	require.NoError(t, fs.Tuf.root.Remove(keyPath))
	require.NoError(t, os.Symlink(sentinel, filepath.Join(fs.Config.TufDir(), keyPath)))
	require.Error(t, fs.Tuf.LoadTuf())
	require.NoError(t, os.Symlink(sentinel, filepath.Join(fs.Config.TufDir(), keyPath+partialFileSuffix)))
	secret, err := fs.Auth.GetHmacSecret()
	require.NoError(t, err)
	signer, err := tuf.NewSigner()
	require.NoError(t, err)
	require.Error(t, fs.Tuf.writeKey(secret, tuf.RoleTargets, signer))
	content, err := os.ReadFile(sentinel)
	require.NoError(t, err)
	require.Equal(t, "keep", string(content))
}

func TestLoadTufV1EncryptedKeys(t *testing.T) {
	fs := newTufTestFs(t)
	require.NoError(t, fs.Tuf.InitTuf())
	hmacSecret, err := fs.Auth.GetHmacSecret()
	require.NoError(t, err)

	// Rewrite each key file the way releases before SHA-384 did.
	for _, role := range tufRoles {
		path := fs.Tuf.keyPath(role)
		raw, err := fs.Tuf.root.ReadFile(path)
		require.NoError(t, err)
		v1Key, err := deriveKeyEncryptionKeyV1(hmacSecret, role)
		require.NoError(t, err)
		_, err = decryptBytes(v1Key, raw)
		require.Error(t, err, "new key files must not use the v1 derivation")

		v2Key, err := deriveKeyEncryptionKey(hmacSecret, role)
		require.NoError(t, err)
		plaintext, err := decryptBytes(v2Key, raw)
		require.NoError(t, err)
		legacy, err := encryptBytes(v1Key, plaintext)
		require.NoError(t, err)
		require.NoError(t, fs.Tuf.root.WriteFile(path, legacy, 0o600))
	}

	require.NoError(t, fs.Tuf.LoadTuf())
	roots, err := fs.Tuf.GetRoots()
	require.NoError(t, err)
	for _, role := range tufRoles {
		require.Equal(t, []string{fs.Tuf.signers[role].Id}, roots[0].Signed.Roles[role].KeyIDs)
	}
}
