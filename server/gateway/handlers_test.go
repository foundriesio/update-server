// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package gateway

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/foundriesio/update-server/clock"
	"github.com/foundriesio/update-server/context"
	"github.com/foundriesio/update-server/server"
	baseStorage "github.com/foundriesio/update-server/storage"
	storage "github.com/foundriesio/update-server/storage/gateway"
	"github.com/foundriesio/update-server/storage/tuf"
)

type testClient struct {
	t   *testing.T
	db  *storage.DbHandle
	fs  *storage.FsHandle
	gw  *storage.Storage
	e   *echo.Echo
	log *slog.Logger

	uuid string
	cert *x509.Certificate
}

func (c testClient) Do(req *http.Request) *httptest.ResponseRecorder {
	req.TLS = &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{c.cert},
	}
	req = req.WithContext(context.CtxWithLog(req.Context(), c.log))
	rec := httptest.NewRecorder()
	c.e.ServeHTTP(rec, req)
	return rec
}

func (c testClient) GET(resource string, status int, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodGet, resource, nil)
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) POST(resource string, status int, data any, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodPost, resource, c.marshalBody(data))
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) PUT(resource string, status int, data any, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodPut, resource, c.marshalBody(data))
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) PATCH(resource string, status int, data any, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodPatch, resource, c.marshalBody(data))
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) marshalHeaders(headers []string, req *http.Request) {
	require.Zero(c.t, len(headers)%2, "Headers must be a sequence of names and values - even number")
	for i := 0; i < len(headers)/2; i++ {
		req.Header.Add(headers[i*2], headers[i*2+1])
	}
}

func (c testClient) marshalBody(data any) io.Reader {
	if s, ok := data.(string); ok {
		return strings.NewReader(s)
	} else if b, ok := data.([]byte); ok {
		return bytes.NewReader(b)
	} else {
		b, err := json.Marshal(data)
		require.NoError(c.t, err)
		return bytes.NewReader(b)
	}
}

func NewTestClient(t *testing.T) *testClient {
	t.Helper()
	tmpDir := t.TempDir()
	fsS, err := storage.NewFs(tmpDir)
	require.NoError(t, err)
	db, err := storage.NewDb(fsS.Config.DbFile())
	require.NoError(t, err)
	gwS, err := storage.NewStorage(db, fsS)
	require.NoError(t, err)

	log, err := context.InitLogger("debug")
	require.NoError(t, err)

	e := server.NewEchoServer()
	RegisterHandlers(e, gwS, "https://does-not-matter")

	uuid := rand.Text() // Base32 encoded 128-bit (16-byte, 26 chars) random string
	tc := testClient{
		t:   t,
		gw:  gwS,
		fs:  fsS,
		db:  db,
		e:   e,
		log: log,

		uuid: uuid,
		cert: newTestCert(t, uuid, time.Now().Add(time.Hour)),
	}
	return &tc
}

func newTestCert(t *testing.T, uuid string, notAfter time.Time) *x509.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber: big.NewInt(notAfter.UnixNano()),
		Subject:      pkix.Name{CommonName: uuid},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, priv.Public(), priv)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert
}

func TestApiDevice(t *testing.T) {
	lastSeen := time.Now().Add(-1 * time.Second).Unix()
	tc := NewTestClient(t)
	deviceBytes := tc.GET("/device", 200)
	var device storage.Device
	require.NoError(t, json.Unmarshal(deviceBytes, &device))
	assert.Equal(t, tc.cert.Subject.CommonName, device.Uuid)
	assert.Less(t, lastSeen, device.LastSeen)
}

func TestCertRotation(t *testing.T) {
	tc := NewTestClient(t)
	oldCert := tc.cert
	_ = tc.GET("/device", 200)

	d, err := tc.gw.DeviceGet(tc.uuid)
	require.NoError(t, err)
	assert.Equal(t, certPEM(tc.cert), d.Cert)

	// Device re-authenticates with a rotated certificate for the same uuid.
	tc.cert = newTestCert(t, tc.uuid, time.Now().Add(2*time.Hour))
	deviceBytes := tc.GET("/device", 200)
	var device storage.Device
	require.NoError(t, json.Unmarshal(deviceBytes, &device))
	assert.Equal(t, tc.uuid, device.Uuid)

	d, err = tc.gw.DeviceGet(tc.uuid)
	require.NoError(t, err)
	assert.Equal(t, certPEM(tc.cert), d.Cert)

	// Rotation records a CertRotationCompleted event.
	eventsFiles, err := tc.fs.Devices.ListFiles(tc.uuid, storage.EventsPrefix, true)
	require.NoError(t, err)
	require.Len(t, eventsFiles, 1)
	eventsSaved, err := tc.fs.Devices.ReadFile(tc.uuid, eventsFiles[0])
	require.NoError(t, err)
	var evt storage.DeviceUpdateEvent
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(eventsSaved)), &evt))
	assert.Equal(t, "CertRotationCompleted", evt.EventType.Id)
	require.NotNil(t, evt.Event.Success)
	assert.True(t, *evt.Event.Success)

	stmt, err := tc.db.Prepare(
		"TestOldCert", "SELECT expires, hash FROM old_certs",
	)
	require.NoError(t, err)
	var expires int64
	var fingerprint []byte
	require.NoError(t, stmt.QueryRow().Scan(&expires, &fingerprint))
	assert.Equal(t, oldCert.NotAfter.Unix(), expires)
	expectedFingerprint := storage.OldCertHash(oldCert.Raw)
	assert.Equal(t, expectedFingerprint, fingerprint)

	// A certificate cannot be rotated back into use while its old entry is live.
	tc.cert = oldCert
	_ = tc.GET("/device", 502)
	d, err = tc.gw.DeviceGet(tc.uuid)
	require.NoError(t, err)
	assert.NotEqual(t, certPEM(tc.cert), d.Cert)
}

func TestExpiredCertRotation(t *testing.T) {
	tc := NewTestClient(t)
	tc.cert = newTestCert(t, tc.uuid, time.Now().Add(-time.Hour))
	_ = tc.GET("/device", 200)

	before := time.Now().Unix()
	tc.cert = newTestCert(t, tc.uuid, time.Now().Add(time.Hour))
	_ = tc.GET("/device", 200)
	after := time.Now().Unix()

	stmt, err := tc.db.Prepare("TestOldCertExpiry", "SELECT expires FROM old_certs")
	require.NoError(t, err)
	var expires int64
	require.NoError(t, stmt.QueryRow().Scan(&expires))
	assert.GreaterOrEqual(t, expires, before)
	assert.LessOrEqual(t, expires, after)

	// Rotation leaves expired entries for the certificate GC daemon.
	tc.cert = newTestCert(t, tc.uuid, time.Now().Add(2*time.Hour))
	_ = tc.GET("/device", 200)
	stmt, err = tc.db.Prepare("TestOldCertCount", "SELECT COUNT(*) FROM old_certs")
	require.NoError(t, err)
	var count int
	require.NoError(t, stmt.QueryRow().Scan(&count))
	assert.Equal(t, 2, count)
}

func TestApiProxy(t *testing.T) {
	tc := NewTestClient(t)
	resBytes := tc.POST("/app-proxy-url", 201, nil)
	proxyUrl, err := url.Parse(string(resBytes))
	require.NoError(t, err)
	token := proxyUrl.Query().Get("token")

	req := httptest.NewRequest(http.MethodHead, "/registry/v2/factory/repo/blobs/sha256:123", nil)
	rec := tc.Do(req)
	require.Equal(t, 401, rec.Code, rec.Body.String())

	req = httptest.NewRequest(http.MethodHead, "/registry/v2/factory/repo/blobs/sha256:123", nil)
	q := req.URL.Query()
	q.Add("token", token)
	req.URL.RawQuery = q.Encode()
	rec = tc.Do(req)
	require.Equal(t, 200, rec.Code, rec.Body.String())
}

func TestCheckIn(t *testing.T) {
	apps := "a,b,c"
	hash := "abcd"
	tag := "tag"
	target := "target"
	tc := NewTestClient(t)
	deviceBytes := tc.GET(
		"/device", 200, "x-ats-dockerapps", apps, "x-ats-ostreehash", hash, "x-ats-tags", tag, "x-ats-target", target)

	var d *storage.Device
	require.NoError(t, json.Unmarshal(deviceBytes, &d))
	assert.Equal(t, apps, d.Apps)
	assert.Equal(t, hash, d.OstreeHash)
	assert.Equal(t, tag, d.Tag)
	assert.Equal(t, target, d.TargetName)

	d, err := tc.gw.DeviceGet(tc.uuid)
	require.NoError(t, err)
	assert.Equal(t, apps, d.Apps)
	assert.Equal(t, hash, d.OstreeHash)
	assert.Equal(t, tag, d.Tag)
	assert.Equal(t, target, d.TargetName)

	// Check that fields are not erased on a partial update
	tag = "switch"
	apps = "a,b,d"
	_ = tc.GET("/device", 200, "x-ats-dockerapps", apps, "x-ats-tags", tag)

	d, err = tc.gw.DeviceGet(tc.uuid)
	require.NoError(t, err)
	assert.Equal(t, apps, d.Apps)
	assert.Equal(t, hash, d.OstreeHash)
	assert.Equal(t, tag, d.Tag)
	assert.Equal(t, target, d.TargetName)
}

func TestConfig(t *testing.T) {
	tc := NewTestClient(t)

	// advance the wall clock forward manually
	now := time.Now().Truncate(time.Second).UTC()
	clock.Now = func() time.Time {
		return now
	}
	defer func() { clock.Now = time.Now }()

	var lastModifiedAt time.Time
	getConfigSince := func(status int, ifModifiedSince time.Time) (cfg map[string]ConfigFile) {
		req := httptest.NewRequest(http.MethodGet, "/config", nil)
		if !ifModifiedSince.IsZero() {
			req.Header.Add("If-Modified-Since", ifModifiedSince.Format(time.RFC1123))
		}
		rec := tc.Do(req)
		require.Equal(t, status, rec.Code)
		if status == 200 {
			var err error
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &cfg))
			lastModifiedAt, err = time.Parse(time.RFC1123, rec.Header().Get("Date"))
			lastModifiedAt = lastModifiedAt.UTC()
			require.NoError(t, err)
		}
		return
	}
	getConfig := func(status int) map[string]ConfigFile {
		return getConfigSince(status, time.Time{}) // Zero time
	}

	checkpoint := now
	tick := func(saveCheckpoint bool) {
		if saveCheckpoint {
			checkpoint = now
		}
		now = now.Add(time.Second)
	}
	tick(true)

	// No config
	cfg := getConfig(204)
	require.Empty(t, cfg)
	require.True(t, lastModifiedAt.IsZero())
	cfg = getConfigSince(204, checkpoint)
	require.Empty(t, cfg)
	tick(false) // This test changes no configs

	checkConfig := func(name, content string, onChanged ...string) {
		v, ok := cfg[name]
		require.True(t, ok)
		require.Equal(t, content, v.Value)
		require.Len(t, v.OnChanged, len(onChanged))
		for idx, item := range onChanged {
			require.Equal(t, item, v.OnChanged[idx])
		}
	}
	checkTimestamp := func(isModified bool) {
		if isModified {
			// Fetched within the second of the change, so dated a second earlier
			require.Equal(t, now.Add(-time.Second), lastModifiedAt)
			cfg1 := getConfigSince(200, checkpoint)
			require.Equal(t, cfg, cfg1)
			cfg1 = getConfigSince(304, now)
			require.Empty(t, cfg1)
		} else {
			require.Equal(t, checkpoint, lastModifiedAt)
			cfg1 := getConfigSince(304, checkpoint)
			require.Empty(t, cfg1)
		}
	}

	// Added factory configs
	require.NoError(t, tc.fs.Configs.WriteFactoryConfig(
		`{"foo":{"Value":"foo content"},"bar":{"Value":"bar content","OnChanged":["/bin/bar"]}}`, "", ""))
	cfg = getConfig(200)
	require.Len(t, cfg, 2)
	checkConfig("foo", "foo content")
	checkConfig("bar", "bar content", "/bin/bar")
	checkTimestamp(true)
	tick(true)

	// Added device configs - override one factory config, adds one more
	require.NoError(t, tc.fs.Configs.WriteDeviceConfig(tc.uuid,
		`{"bar":{"Value":"bar device"},"baz":{"Value":"baz device"}}`, "", ""))
	cfg = getConfig(200)
	require.Len(t, cfg, 3)
	checkConfig("foo", "foo content")
	checkConfig("bar", "bar device")
	checkConfig("baz", "baz device")
	checkTimestamp(true)
	tick(true)

	// Added group configs, group not set
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("first",
		`{"baz":{"Value":"first baz"},"toe":{"Value":"first toe"}}`, "", ""))
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("second",
		`{"bar":{"Value":"second bar"},"baz":{"Value":"second baz"}}`, "", ""))
	cfg = getConfig(200)
	require.Len(t, cfg, 3)
	checkConfig("foo", "foo content")
	checkConfig("bar", "bar device")
	checkConfig("baz", "baz device")
	// Next test sets device group which were created above; hence the checkpoint advances despite no config change here.
	checkTimestamp(false)
	tick(true)

	// SQLite sets group_name_modified_at inside a trigger. Override it to our desired value.
	// A rudimentary test is to verify that the group_name_modified_at inside a table was set to some non-zero value.
	setGroupStmt, err := tc.db.Prepare("TestUpdateGroup",
		`UPDATE devices SET labels=jsonb_set(labels,'$.group',?) WHERE uuid=?`)
	require.NoError(t, err)
	setGroupModifiedStmt, err := tc.db.Prepare("TestUpdateGroupModified",
		"UPDATE devices SET group_name_modified_at=? WHERE uuid=? AND group_name_modified_at != 0")
	require.NoError(t, err)
	setGroup := func(group string) {
		_, err := setGroupStmt.Exec(group, tc.uuid)
		require.NoError(t, err)
		_, err = setGroupModifiedStmt.Exec(now.Unix(), tc.uuid)
		require.NoError(t, err)
	}

	// Set first group - adds two configs, one is overridden by device config
	setGroup("first")
	cfg = getConfig(200)
	require.Len(t, cfg, 4)
	checkConfig("foo", "foo content")
	checkConfig("bar", "bar device")
	checkConfig("baz", "baz device")
	checkConfig("toe", "first toe")
	checkTimestamp(true)
	tick(true)

	// Set second group - adds one config, overrides one factory config, both are overridden by device config
	setGroup("second")
	cfg = getConfig(200)
	require.Len(t, cfg, 3)
	checkConfig("foo", "foo content")
	checkConfig("bar", "bar device")
	checkConfig("baz", "baz device")
	checkTimestamp(true)
	tick(true)

	// Changed device config - remove one factory/group override, keep another group override, add one more config
	require.NoError(t, tc.fs.Configs.WriteDeviceConfig(tc.uuid,
		`{"ooh":{"Value":"ooh device"},"baz":{"Value":"baz device"}}`, "", ""))
	cfg = getConfig(200)
	require.Len(t, cfg, 4)
	checkConfig("foo", "foo content")
	checkConfig("bar", "second bar")
	checkConfig("baz", "baz device")
	checkConfig("ooh", "ooh device")
	checkTimestamp(true)
	tick(true)

	// Changed group config - remove factory override, add one more config
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("second",
		`{"tip":{"Value":"second tip","OnChanged":["/big/tip"]},"baz":{"Value":"second baz"}}`, "", ""))
	cfg = getConfig(200)
	require.Len(t, cfg, 5)
	checkConfig("foo", "foo content")
	checkConfig("bar", "bar content", "/bin/bar")
	checkConfig("baz", "baz device")
	checkConfig("ooh", "ooh device")
	checkConfig("tip", "second tip", "/big/tip")
	checkTimestamp(true)
	tick(true)

	// Changed factory config - remove one config
	require.NoError(t, tc.fs.Configs.WriteFactoryConfig(
		`{"bar":{"Value":"bar content","OnChanged":["/bin/bar"]}}`, "", ""))
	cfg = getConfig(200)
	require.Len(t, cfg, 4)
	checkConfig("bar", "bar content", "/bin/bar")
	checkConfig("baz", "baz device")
	checkConfig("ooh", "ooh device")
	checkConfig("tip", "second tip", "/big/tip")
	checkTimestamp(true)
	tick(true)

	// Set third group, no group config
	setGroup("third")
	cfg = getConfig(200)
	require.Len(t, cfg, 3)
	checkConfig("bar", "bar content", "/bin/bar")
	checkConfig("baz", "baz device")
	checkConfig("ooh", "ooh device")
	checkTimestamp(true)
}

func TestConfigChangedTwiceInOneSecond(t *testing.T) {
	tc := NewTestClient(t)

	now := time.Now().Truncate(time.Second).UTC()
	clock.Now = func() time.Time {
		return now
	}
	defer func() { clock.Now = time.Now }()

	getConfigSince := func(status int, ifModifiedSince time.Time) (map[string]ConfigFile, time.Time) {
		req := httptest.NewRequest(http.MethodGet, "/config", nil)
		req.Header.Add("If-Modified-Since", ifModifiedSince.Format(time.RFC1123))
		rec := tc.Do(req)
		require.Equal(t, status, rec.Code)
		if status != 200 {
			return nil, ifModifiedSince
		}
		var cfg map[string]ConfigFile
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &cfg))
		date, err := time.Parse(time.RFC1123, rec.Header().Get("Date"))
		require.NoError(t, err)
		return cfg, date.UTC()
	}

	require.NoError(t, tc.fs.Configs.WriteDeviceConfig(tc.uuid, `{"foo":{"Value":"first"}}`, "", ""))
	cfg, since := getConfigSince(200, now.Add(-time.Hour))
	require.Equal(t, "first", cfg["foo"].Value)

	// Changed again within the same second: the device must still get it
	require.NoError(t, tc.fs.Configs.WriteDeviceConfig(tc.uuid, `{"foo":{"Value":"second"}}`, "", ""))
	cfg, since = getConfigSince(200, since)
	require.Equal(t, "second", cfg["foo"].Value)

	// Once that second is over, the device fetches the config once more and then gets 304s
	now = now.Add(time.Second)
	cfg, since = getConfigSince(200, since)
	require.Equal(t, "second", cfg["foo"].Value)
	require.Equal(t, now.Add(-time.Second), since)
	_, _ = getConfigSince(304, since)
}

func TestConfigPatch(t *testing.T) {
	tc := NewTestClient(t)

	getConfig := func() map[string]ConfigFile {
		var cfg map[string]ConfigFile
		require.NoError(t, json.Unmarshal(tc.GET("/config", 200), &cfg))
		return cfg
	}

	// A malformed JSON body is rejected
	_ = tc.PATCH("/config", 400, "not json")

	// An unknown config file name is rejected
	_ = tc.PATCH("/config", 400, ConfigCreate{
		Reason: "bad name",
		Files:  []ConfigFileCreate{{Name: "not-a-real-file", Value: "x"}},
	})

	// A reason containing characters outside the allowlist (e.g. a newline) is rejected
	_ = tc.PATCH("/config", 400, ConfigCreate{
		Reason: "line1\nline2:evil:stuff",
		Files:  []ConfigFileCreate{{Name: "wireguard-client", Value: "x"}},
	})

	// A reason exceeding the maximum length is rejected
	_ = tc.PATCH("/config", 400, ConfigCreate{
		Reason: strings.Repeat("x", 201),
		Files:  []ConfigFileCreate{{Name: "wireguard-client", Value: "x"}},
	})

	// None of the rejected requests should have created a device config
	_ = tc.GET("/config", 204)

	// Add a wireguard-client config file
	_ = tc.PATCH("/config", 201, ConfigCreate{
		Reason: "enable wireguard",
		Files: []ConfigFileCreate{
			{Name: "wireguard-client", Value: "wg-config-1", OnChanged: []string{"/bin/wg-up"}},
		},
	})
	cfg := getConfig()
	require.Len(t, cfg, 1)
	require.Equal(t, "wg-config-1", cfg["wireguard-client"].Value)
	require.Equal(t, []string{"/bin/wg-up"}, cfg["wireguard-client"].OnChanged)
	require.False(t, cfg["wireguard-client"].Unencrypted)

	// Adding fio-remote-actions preserves the existing wireguard-client config
	unencrypted := true
	_ = tc.PATCH("/config", 201, ConfigCreate{
		Reason: "enable remote actions",
		Files: []ConfigFileCreate{
			{Name: "fio-remote-actions", Value: "actions-1", Unencrypted: &unencrypted},
		},
	})
	cfg = getConfig()
	require.Len(t, cfg, 2)
	require.Equal(t, "wg-config-1", cfg["wireguard-client"].Value)
	require.Equal(t, "actions-1", cfg["fio-remote-actions"].Value)
	require.True(t, cfg["fio-remote-actions"].Unencrypted)

	// Patching an existing config file name replaces its content
	_ = tc.PATCH("/config", 201, ConfigCreate{
		Reason: "rotate wireguard key",
		Files: []ConfigFileCreate{
			{Name: "wireguard-client", Value: "wg-config-2"},
		},
	})
	cfg = getConfig()
	require.Len(t, cfg, 2)
	require.Equal(t, "wg-config-2", cfg["wireguard-client"].Value)
	require.Empty(t, cfg["wireguard-client"].OnChanged)
	require.Equal(t, "actions-1", cfg["fio-remote-actions"].Value)

	// A request with any unknown file name is rejected in full, even if it also contains valid entries
	_ = tc.PATCH("/config", 400, ConfigCreate{
		Reason: "mixed",
		Files: []ConfigFileCreate{
			{Name: "wireguard-client", Value: "should-not-apply"},
			{Name: "not-a-real-file", Value: "x"},
		},
	})
	cfg = getConfig()
	require.Equal(t, "wg-config-2", cfg["wireguard-client"].Value)
}

func TestConfigSota(t *testing.T) {
	tc := NewTestClient(t)
	_ = tc.GET("/device", 200) // auto-register before setting group

	setGroupStmt, err := tc.db.Prepare("TestUpdateGroup",
		`UPDATE devices SET labels=jsonb_set(labels,'$.group',?) WHERE uuid=?`)
	require.NoError(t, err)
	_, err = setGroupStmt.Exec("group", tc.uuid)
	require.NoError(t, err)

	marshalSota := func(cfg string) string {
		jsonCfg, e := json.Marshal(cfg)
		require.NoError(t, e)
		return fmt.Sprintf(`{"%s":{"Value":%s}}`, storage.ConfigSotaOverride, string(jsonCfg))
	}

	cfg := marshalSota("[pacman]\ntags='factory'\napps='factory'\n[madman]\nfoo='bar'\n")
	require.NoError(t, tc.fs.Configs.WriteFactoryConfig(cfg, "bob", ""))
	cfg = marshalSota("[pacman]\ntags='group'\n[madman]\nbar='baz'\n")
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("group", cfg, "alice", "No reason"))
	cfg = marshalSota("[pacman]\napps='device'\n[badman]\nfoo='bar'\n")
	require.NoError(t, tc.fs.Configs.WriteDeviceConfig(tc.uuid, cfg, "badman", "behind blue eyes"))

	// TOML library uses double-quotes for values, sorts everything alphabetically, and puts spaces around equality.
	mergedCfg := marshalSota(`[badman]
foo = "bar"

[madman]
bar = "baz"
foo = "bar"

[pacman]
apps = "device"
tags = "group"
`)
	time.Sleep(4 * time.Millisecond)
	beforeRequest := time.Now().Unix()
	time.Sleep(4 * time.Millisecond)
	serverCfg := strings.Trim(string(tc.GET("/config", 200)), "\n")
	require.Equal(t, mergedCfg, serverCfg)

	// Verify that the applied config was persisted.
	raw, err := tc.fs.Devices.ReadFile(tc.uuid, storage.ConfigAppliedFile)
	require.NoError(t, err)
	var applied baseStorage.AppliedConfigs
	require.NoError(t, json.Unmarshal([]byte(raw), &applied))
	assert.GreaterOrEqual(t, applied.AppliedAt, beforeRequest)
	assert.LessOrEqual(t, applied.AppliedAt, time.Now().Unix())
	require.Contains(t, applied.Files, storage.ConfigSotaOverride)
	// The merged TOML value stored in the envelope should match what the server sent.
	assert.JSONEq(t, mergedCfg, fmt.Sprintf(`{"%s":{"Value":%s}}`,
		storage.ConfigSotaOverride,
		func() string {
			b, e := json.Marshal(applied.Files[storage.ConfigSotaOverride].Value)
			require.NoError(t, e)
			return string(b)
		}()),
	)
	assert.GreaterOrEqual(t, beforeRequest, applied.AuditTrail[0].CreatedAt)
	assert.Equal(t, "bob", applied.AuditTrail[0].CreatedBy)
	assert.Empty(t, applied.AuditTrail[0].Reason)
	assert.Empty(t, applied.AuditTrail[0].Auxiliary)
	assert.GreaterOrEqual(t, beforeRequest, applied.AuditTrail[1].CreatedAt)
	assert.Equal(t, "alice", applied.AuditTrail[1].CreatedBy)
	assert.Equal(t, "No reason", applied.AuditTrail[1].Reason)
	assert.Equal(t, "group", applied.AuditTrail[1].Auxiliary)
	assert.GreaterOrEqual(t, beforeRequest, applied.AuditTrail[2].CreatedAt)
	assert.Equal(t, "badman", applied.AuditTrail[2].CreatedBy)
	assert.Equal(t, "behind blue eyes", applied.AuditTrail[2].Reason)
	assert.Equal(t, tc.uuid, applied.AuditTrail[2].Auxiliary)
}

func TestInfo(t *testing.T) {
	akInfo := "[config]\nkey=value"
	hwInfo := `{"key":"value"}`
	hwInfoBad := `{key=value}`
	nwInfo := `{"hostname":"example.org"}`
	nwInfoBad := `{"hostname":123}`
	stInfo := `{"deviceTime":"2025-09-12T10:00:00Z"}`
	stInfo1 := `{"deviceTime":"2025-09-12T10:00:05Z"}`
	stInfoBad := `{"deviceTime":"2025-09-12 10:00:00"}`

	tc := NewTestClient(t)
	_ = tc.PUT("/system_info", 200, hwInfo)
	_ = tc.PUT("/system_info", 400, hwInfoBad)
	_ = tc.PUT("/system_info/config", 200, akInfo)
	_ = tc.PUT("/system_info/network", 200, nwInfo)
	_ = tc.PUT("/system_info/network", 400, nwInfoBad)
	_ = tc.POST("/apps-states", 200, stInfo)
	_ = tc.POST("/apps-states", 200, stInfo1)
	_ = tc.POST("/apps-states", 400, stInfoBad)

	aboveLimit := string(make([]byte, 100*1024+1)) // 100KB of zeroes + one byte
	_ = tc.PUT("/system_info/config", 413, aboveLimit)

	data, err := tc.fs.Devices.ReadFile(tc.uuid, storage.AktomlFile)
	assert.NoError(t, err)
	assert.Equal(t, akInfo, data)
	data, err = tc.fs.Devices.ReadFile(tc.uuid, storage.HwInfoFile)
	assert.NoError(t, err)
	assert.Equal(t, hwInfo, data)
	data, err = tc.fs.Devices.ReadFile(tc.uuid, storage.NetInfoFile)
	assert.NoError(t, err)
	assert.Equal(t, nwInfo, data)

	states, err := tc.fs.Devices.ListFiles(tc.uuid, storage.StatesPrefix, true)
	require.NoError(t, err)
	assert.Len(t, states, 2)
	exp := []string{stInfo, stInfo1}
	for idx, name := range states {
		data, err = tc.fs.Devices.ReadFile(tc.uuid, name)
		assert.NoError(t, err)
		assert.Equal(t, exp[idx], data)
	}

	// apps states rollover
	for i := 0; i < 15; i++ {
		_ = tc.POST("/apps-states", 200, stInfo1)
	}
	states, err = tc.fs.Devices.ListFiles(tc.uuid, storage.StatesPrefix, true)
	require.NoError(t, err)
	assert.Len(t, states, 10)
	for _, name := range states {
		data, err = tc.fs.Devices.ReadFile(tc.uuid, name)
		assert.NoError(t, err)
		assert.Equal(t, stInfo1, data)
	}
}

func TestEvents(t *testing.T) {
	var (
		eventSatus = `{"id":"dead","deviceTime":"2023-12-12T12:00:00Z",` +
			`"event":{"correlationId":"feed","ecu":"","targetName":"metam","version":"42"},` +
			`"eventType":{"id":"satus","version":123}}`
		eventFinis = `{"id":"beaf","deviceTime":"2023-12-12T12:00:42Z",` +
			`"event":{"correlationId":"feed","ecu":"","targetName":"metam","version":"42"},` +
			`"eventType":{"id":"finis","version":123}}`
		eventBadDate = `{"id":"dodo","deviceTime":"omghf",` +
			`"event":{"correlationId":"feed","ecu":"","targetName":"metam","version":"42"},` +
			`"eventType":{"id":"dies","version":123}}`
		eventBadId = `{"id":"","deviceTime":"2023-12-12T12:00:55Z",` +
			`"event":{"correlationId":"feed","ecu":"","targetName":"metam","version":"42"},` +
			`"eventType":{"id":"fraus","version":123}}`
		eventBadCorrId = `{"id":"kiwi","deviceTime":"2023-12-12T12:00:55Z",` +
			`"event":{"correlationId":"","ecu":"","targetName":"metam","version":"42"},` +
			`"eventType":{"id":"fraus","version":123}}`

		eventsGood    = fmt.Sprintf(`[%s,%s]`, eventSatus, eventFinis)
		eventsBadData = fmt.Sprintf(`[%s,%s,%s]`, eventBadDate, eventBadId, eventBadCorrId)
		eventsBadJson = "here we go"
	)

	tc := NewTestClient(t)
	_ = tc.POST("/events", 200, eventsGood)
	// The server stamps the bad date with its own clock, so allow every second the POST spanned.
	sentAt := time.Now().UTC().Truncate(time.Second)
	_ = tc.POST("/events", 200, eventsBadData)
	receivedAt := time.Now().UTC()
	_ = tc.POST("/events", 400, eventsBadJson)

	eventsFiles, err := tc.fs.Devices.ListFiles(tc.uuid, storage.EventsPrefix, true)
	require.NoError(t, err)
	assert.Len(t, eventsFiles, 1)
	eventsSaved, err := tc.fs.Devices.ReadFile(tc.uuid, eventsFiles[0])
	require.NoError(t, err)
	var wantSaved []string
	for ts := sentAt; !ts.After(receivedAt); ts = ts.Add(time.Second) {
		eventFixedDate := strings.Replace(eventBadDate, "omghf", ts.Format(time.RFC3339), 1)
		wantSaved = append(wantSaved, fmt.Sprintf("%s\n%s\n%s\n", eventSatus, eventFinis, eventFixedDate))
	}
	assert.Contains(t, wantSaved, eventsSaved)
}

func TestTufMeta(t *testing.T) {
	tcCi42 := NewTestClient(t)
	tcCi137 := NewTestClient(t)

	// Positive test bed
	tests := []struct {
		tc     *testClient // test client
		name   string      // test name and file data
		tag    string      // x-ats-tags header value
		update string      // update name, set for the device
		role   string      // URL's leaf path and file name
	}{
		{tcCi42, "CI test 1.root.json", "test", "42", "1.root.json"},
		{tcCi42, "CI test 3.root.json", "test", "42", "3.root.json"},
		{tcCi42, "CI test timestamp.json", "test", "42", "timestamp.json"},
		{tcCi42, "CI test snapshot.json", "test", "42", "snapshot.json"},
		{tcCi42, "CI test targets.json", "test", "42", "targets.json"},
		{tcCi137, "CI test 137 targets.json", "test", "137", "targets.json"},
	}

	// Pre-create devices and set their update names before tests
	visited := make(map[*testClient]string, 4)
	for _, ts := range tests {
		if update, ok := visited[ts.tc]; ok {
			// Update must be equal for the same device across test cases.
			require.Equal(t, update, ts.update, ts.name)
		} else {
			visited[ts.tc] = ts.update
			_ = ts.tc.GET("/device", 200) // This creates the device via auto-register
			stmt, err := ts.tc.db.Prepare("TestUpdateUpdate", "UPDATE devices SET update_name=? WHERE uuid=?")
			require.NoError(t, err, ts.name)
			_, err = stmt.Exec(ts.update, ts.tc.cert.Subject.CommonName)
			require.NoError(t, err, ts.name)
		}
	}

	// Pre-create TUF data before tests
	var err error
	for _, ts := range tests {
		err = ts.tc.fs.Updates.Tuf.WriteFile(ts.update, ts.role, ts.name)
		require.NoError(t, err, ts.name)
	}

	// Finally, run the test
	for _, ts := range tests {
		t.Run(ts.name, func(t *testing.T) {
			ts.tc.t = t // Use sub-test testing handle
			roleBytes := ts.tc.GET("/repo/"+ts.role, 200, "x-ats-tags", ts.tag)
			assert.Equal(t, ts.name, string(roleBytes))
		})
		ts.tc.t = t // Restore parent test testing handle
	}

	// A few negative tests
	t.Run("Missing five.root.json", func(t *testing.T) {
		tcCi42.t = t
		_ = tcCi42.GET("/repo/five.root.json", 404, "x-ats-tags", "test")
	})
	t.Run("Missing 5.root.json", func(t *testing.T) {
		tcCi42.t = t
		_ = tcCi42.GET("/repo/5.root.json", 404, "x-ats-tags", "test")
	})
}

func TestTufMetaNoUpdate(t *testing.T) {
	tc := NewTestClient(t)
	_ = tc.GET("/device", 200) // This creates the device via auto-register

	// Without tuf-init there is no default metadata to serve.
	_ = tc.GET("/repo/targets.json", 404, "x-ats-tags", "test")

	require.NoError(t, tc.fs.Auth.InitHmacSecret())
	require.NoError(t, tc.fs.Tuf.InitTuf())

	for _, role := range []string{"1.root.json", "timestamp.json", "snapshot.json", "targets.json"} {
		t.Run(role, func(t *testing.T) {
			tc.t = t
			_ = tc.GET("/repo/"+role, 200, "x-ats-tags", "test")
		})
		tc.t = t
	}

	var targets tuf.AtsTufTargets
	require.NoError(t, json.Unmarshal(tc.GET("/repo/targets.json", 200, "x-ats-tags", "test"), &targets))
	assert.Equal(t, 1, targets.Signed.Version)
	assert.Empty(t, targets.Signed.Targets)

	_ = tc.GET("/repo/2.root.json", 404, "x-ats-tags", "test")
}

func TestOstree(t *testing.T) {
	tcCi42 := NewTestClient(t)
	tcCi137 := NewTestClient(t)
	tcCi42b := NewTestClient(t)
	tcCi137b := NewTestClient(t)

	// Positive test bed
	tests := []struct {
		tc     *testClient // test client
		name   string      // test name and file data
		tag    string      // x-ats-tags header value
		update string      // update name, set for the device
		path   string      // URL's leaf path and file name
	}{
		{tcCi42, "CI test config", "test", "42", "config"},
		{tcCi42, "CI test objects", "test", "42", "objects/foo"},
		{tcCi42, "CI test deltas", "test", "42", "deltas/foo"},
		{tcCi42, "CI test delta indexes", "test", "42", "delta-indexes/foo"},
		{tcCi42, "CI test delta stats", "test", "42", "delta-stats/foo"},
		{tcCi42, "CI test summary", "test", "42", "summary"},
		{tcCi137, "CI beta config", "beta", "137", "config"},
		{tcCi137, "CI beta objects", "beta", "137", "objects/bar"},
		{tcCi42b, "CI beta2 config", "beta", "42", "config"},
		{tcCi42b, "CI beta2 objects", "beta", "42", "objects/bar"},
		{tcCi137b, "CI prod config", "prod", "137", "config"},
		{tcCi137b, "CI prod objects", "prod", "137", "objects/foo"},
	}

	// Pre-create devices and set their update names before tests
	visited := make(map[*testClient][2]string, 4)
	for _, ts := range tests {
		if tagAndUpdate, ok := visited[ts.tc]; ok {
			// Update and tag must be equal for the same device across test cases.
			require.Equal(t, tagAndUpdate[0], ts.tag, ts.name)
			require.Equal(t, tagAndUpdate[1], ts.update, ts.name)
		} else {
			visited[ts.tc] = [2]string{ts.tag, ts.update}
			_ = ts.tc.GET("/device", 200) // This creates the device via auto-register
			stmt, err := ts.tc.db.Prepare("TestUpdateUpdate", "UPDATE devices SET update_name=?, tag=? WHERE uuid=?")
			require.NoError(t, err, ts.name)
			_, err = stmt.Exec(ts.update, ts.tag, ts.tc.cert.Subject.CommonName)
			require.NoError(t, err, ts.name)
		}
	}

	writeFile := func(h baseStorage.UpdatesFsHandle, update, path, content string) error {
		if parts := strings.Split(path, "/"); len(parts) > 1 {
			require.Len(t, parts, 2, content) // Only level 1 depth in tests
			if err := os.MkdirAll(h.FilePath(update, parts[0]), 0o750); err != nil {
				return err
			}
		}
		return h.WriteFile(update, path, content)
	}

	// Pre-create TUF data before tests
	var err error
	for _, ts := range tests {
		err = writeFile(ts.tc.fs.Updates.Ostree, ts.update, ts.path, ts.name)
		require.NoError(t, err, ts.name)
	}

	// Finally, run the test
	for _, ts := range tests {
		t.Run(ts.name, func(t *testing.T) {
			ts.tc.t = t // Use sub-test testing handle
			fileBytes := ts.tc.GET("/ostree/"+ts.path, 200)
			assert.Equal(t, ts.name, string(fileBytes))
		})
		ts.tc.t = t // Restore parent test testing handle
	}

	// A few negative tests
	t.Run("Path traversal", func(t *testing.T) {
		require.NoError(t, tcCi42.fs.Certs.WriteFile("test-escape", []byte("42")))
		tcCi42.t = t
		_ = tcCi42.GET("/ostree/../../../certs/test-escape", 404)
	})
	t.Run("Wrong endpoint", func(t *testing.T) {
		tcCi42.t = t
		_ = tcCi42.GET("/ostree/foo", 404)
	})
	t.Run("Missing objects", func(t *testing.T) {
		tcCi42.t = t
		_ = tcCi42.GET("/ostree/objects/bar", 404)
	})
	t.Run("Download URLs", func(t *testing.T) {
		tcCi42.t = t
		body := tcCi42.POST("/ostree/download-urls", 200, nil)
		var urls []struct {
			DownloadUrl string `json:"download_url"`
			AccessToken string `json:"access_token"`
		}
		require.NoError(t, json.Unmarshal(body, &urls))
		require.Len(t, urls, 1)
		assert.NotEmpty(t, urls[0].DownloadUrl)
		assert.NotEmpty(t, urls[0].AccessToken)

		// The issued token must authenticate a GET /ostree/* fetch without mTLS.
		req := httptest.NewRequest(http.MethodGet, "/ostree/config", nil)
		req.TLS = &tls.ConnectionState{} // no client certificate
		req.Header.Set("Authorization", "Bearer "+urls[0].AccessToken)
		req = req.WithContext(context.CtxWithLog(req.Context(), tcCi42.log))
		rec := httptest.NewRecorder()
		tcCi42.e.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)
		assert.Equal(t, "CI test config", rec.Body.String())
	})
	t.Run("Summary signature", func(t *testing.T) {
		tcCi42.t = t
		_ = tcCi42.GET("/ostree/summary.sig", 404)
	})
}

func TestArtifactFilename(t *testing.T) {
	tc := NewTestClient(t)
	testid := string(tc.POST("/tests", 201, testCreateBody{Name: "filename-test"}))
	d, err := tc.gw.DeviceGet(tc.uuid)
	require.NoError(t, err)
	prefix := baseStorage.TestArtifactsPrefix + "-" + testid + "_"

	for _, name := range []string{
		"", ".", "..", "../..", "../../escape", "subdir/file.txt",
		"/absolute.txt", `subdir\file.txt`, "file name.txt", "file:stream",
		"file\n", "file\x00", "café.txt", "%2e%2e%2fescape", "file?.txt",
	} {
		t.Run("invalid/"+name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader("artifact"))
			ctx := CtxWithDevice(CtxWithLog(req.Context(), tc.log), d)
			c := tc.e.NewContext(req.WithContext(ctx), httptest.NewRecorder()) //nolint:unqueryvet // HTTP context setup does not start a transaction.
			c.SetParamNames("testid", "path")
			c.SetParamValues(testid, name)
			err := (handlers{}).testArtifact(c)
			var httpErr *echo.HTTPError
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusBadRequest, httpErr.Code)
		})
	}
	files, err := tc.fs.Devices.ListFiles(tc.uuid, prefix, true)
	require.NoError(t, err)
	require.Empty(t, files)

	for _, name := range []string{"Az09-_.log", "a", ".hidden", "file..txt"} {
		t.Run("valid/"+name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/tests/"+testid+"/"+name, strings.NewReader("artifact"))
			require.Equal(t, http.StatusOK, tc.Do(req).Code)
			content, err := tc.fs.Devices.ReadFile(tc.uuid, prefix+name)
			require.NoError(t, err)
			require.Equal(t, "artifact", content)
		})
	}
}

func TestApiFiotest(t *testing.T) {
	tc := NewTestClient(t)

	content := `{"name": "test-1"}`
	resp := tc.POST("/tests", 201, []byte(content))
	testid := string(resp)

	content = `{
			"status": "PASSED",
			"details": "detail x",
			"results": [
				{
					"name": "tr-1",
					"status": "FAILED"
				},
				{
					"name": "tr-2",
					"status": "PASSED",
					"local_ts": 1597802911.1365469,
					"details": "tr2-detail",
					"metrics": {
						"m1": 12,
						"m2": 42.1
					}
				}
			],
			"artifacts": ["console.txt"]
		}`
	out := tc.PUT("/tests/"+testid, 200, []byte(content))

	type signedUrl struct {
		Url         string `json:"url"`
		ContentType string `json:"content-type"`
	}
	var urls map[string]signedUrl
	require.NoError(t, json.Unmarshal(out, &urls))
	for name, signed := range urls {
		tc.PUT(signed.Url, 200, []byte(name+"BLAH"))
	}

	prefix := baseStorage.TestArtifactsPrefix + "-" + testid + "_"
	files, err := tc.fs.Devices.ListFiles(tc.cert.Subject.CommonName, prefix, true)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, prefix+"console.txt", files[0])
}
