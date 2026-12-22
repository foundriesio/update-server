// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause

package api

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/foundriesio/update-server/auth"
	"github.com/foundriesio/update-server/context"
	"github.com/foundriesio/update-server/server"
	"github.com/foundriesio/update-server/server/ui/daemons"
	"github.com/foundriesio/update-server/storage"
	apiStorage "github.com/foundriesio/update-server/storage/api"
	gatewayStorage "github.com/foundriesio/update-server/storage/gateway"
	storageTesting "github.com/foundriesio/update-server/storage/testing"
	"github.com/foundriesio/update-server/storage/users"
	"github.com/foundriesio/update-server/version"
)

func generateUpdateEvents(corId, pack string, num int) []storage.DeviceUpdateEvent {
	events := make([]storage.DeviceUpdateEvent, num)
	for i := 0; i < num; i++ {
		events[i] = storage.DeviceUpdateEvent{
			Id:         fmt.Sprintf("%d_%s", i, corId),
			DeviceTime: "2023-12-12T12:00:00",
			Event: storage.DeviceEvent{
				CorrelationId: corId,
				Ecu:           "",
				Success:       nil,
				TargetName:    "intel-corei7-64-lmp-23",
				Version:       "23",
				Details:       pack,
			},
			EventType: storage.DeviceEventType{
				Id:      "EcuDownloadStarted",
				Version: 0,
			},
		}
	}
	return events
}

type testClient struct {
	t   *testing.T
	ctx Context
	fs  *apiStorage.FsHandle
	api *apiStorage.Storage
	gw  *gatewayStorage.Storage
	u   *users.User
	e   *echo.Echo

	users *users.Storage
}

func (c testClient) Do(req *http.Request) *httptest.ResponseRecorder {
	req = req.WithContext(c.ctx)
	rec := httptest.NewRecorder()
	c.e.ServeHTTP(rec, req)
	return rec
}

// safeRecorder guards an httptest.ResponseRecorder that a handler goroutine
// is still writing to (e.g. an open SSE stream), so tests can read it
// without racing the writer.
type safeRecorder struct {
	mu  sync.Mutex
	rec *httptest.ResponseRecorder
}

func (r *safeRecorder) Header() http.Header { return r.rec.Header() }

func (r *safeRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Write(b)
}

func (r *safeRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.WriteHeader(code)
}

func (r *safeRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.Flush()
}

func (r *safeRecorder) Code() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Code
}

func (r *safeRecorder) BodyString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Body.String()
}

func (c testClient) DoAsync(req *http.Request, done chan<- bool) *safeRecorder {
	req = req.WithContext(c.ctx)
	rec := &safeRecorder{rec: httptest.NewRecorder()}
	go func() {
		c.e.ServeHTTP(rec, req)
		if done != nil {
			done <- true
			close(done)
		}
	}()
	return rec
}

// waitDone blocks until the DoAsync handler goroutine finishes.
func (c testClient) waitDone(done <-chan bool) {
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.Fail(c.t, "handler did not finish")
	}
}

func (c testClient) assertNotDone(done <-chan bool) {
	select {
	case <-done:
		require.Fail(c.t, "Must be not done")
	default:
		break
	}
}

func (c testClient) assertConfigs(response []byte, reason, files string) {
	var cfg configFileSet
	require.NoError(c.t, json.Unmarshal(response, &cfg))
	assert.Equal(c.t, files, string(cfg.Files))
	assert.Equal(c.t, reason, cfg.Reason)
	assert.Equal(c.t, c.u.Username, cfg.CreatedBy)
	assert.LessOrEqual(c.t, time.Now().Add(-time.Second).Unix(), cfg.CreatedAt)
}

func (c testClient) assertConfigsHistory(response []byte, reason string, files ...string) {
	require.LessOrEqual(c.t, 1, len(files))
	var history []configFileSet
	require.NoError(c.t, json.Unmarshal(response, &history))
	assert.Len(c.t, history, len(files))
	for idx, cfg := range history {
		if idx >= len(files) {
			break
		}
		assert.Equal(c.t, files[idx], string(cfg.Files))
		if idx == 0 {
			assert.Equal(c.t, reason, cfg.Reason)
			assert.Equal(c.t, c.u.Username, cfg.CreatedBy)
			assert.LessOrEqual(c.t, time.Now().Add(-time.Second).Unix(), cfg.CreatedAt)
		}
	}
}

func (c testClient) GET(resource string, status int, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodGet, "/v1"+resource, nil)
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) DELETE(resource string, status int, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodDelete, "/v1"+resource, nil)
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}
func (c testClient) PATCH(resource string, status int, data any, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodPatch, "/v1"+resource, c.marshalBody(data))
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) POST(resource string, status int, body io.Reader, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodPost, "/v1"+resource, body)
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) PUT(resource string, status int, data any, headers ...string) []byte {
	req := httptest.NewRequest(http.MethodPut, "/v1"+resource, c.marshalBody(data))
	c.marshalHeaders(headers, req)
	rec := c.Do(req)
	require.Equal(c.t, status, rec.Code)
	return rec.Body.Bytes()
}

func (c testClient) marshalHeaders(headers []string, req *http.Request) {
	require.Zero(c.t, len(headers)%2, "Headers must be a sequence of names and values - even number")
	req.Header.Set("Authorization", "unit-test") // needed for csrfCheck middleware to work in tests
	for i := 0; i < len(headers)/2; i++ {
		req.Header.Add(headers[i*2], headers[i*2+1])
	}
}

func (c testClient) marshalBody(data any) io.Reader {
	if s, ok := data.(string); ok {
		return strings.NewReader(s)
	} else if b, ok := data.([]byte); ok {
		return bytes.NewReader(b)
	} else if r, ok := data.(io.Reader); ok {
		return r
	} else {
		b, err := json.Marshal(data)
		require.NoError(c.t, err)
		return bytes.NewReader(b)
	}
}

type testAuthProvider struct {
	user *users.User
}

func (testAuthProvider) Name() string {
	return "test"
}

func (p testAuthProvider) Configure(e *echo.Echo, userS *users.Storage, config *storage.AuthConfig, pageCtx auth.PageContextBuilder) error {
	return nil
}

func (p testAuthProvider) GetUser(c echo.Context) (*users.User, error) {
	return p.user, nil
}

func (p testAuthProvider) GetSession(c echo.Context) (*auth.Session, error) {
	return &auth.Session{}, nil
}

func (testAuthProvider) DropSession(echo.Context, *auth.Session) {
}

func (testAuthProvider) GetRateLimiterMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return next
	}
}

func NewTestClient(t *testing.T) *testClient {
	t.Helper()
	return NewTestClientWithCA(t, "")
}

func NewTestClientWithCA(t *testing.T, org string) *testClient {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	fsS, err := apiStorage.NewFs(tmpDir)
	require.NoError(t, err)
	require.NoError(t, fsS.Auth.InitHmacSecret())
	db, err := apiStorage.NewDb(filepath.Join(tmpDir, apiStorage.DbFile))
	require.NoError(t, err)
	apiS, err := apiStorage.NewStorage(db, fsS)
	require.NoError(t, err)
	gwS, err := gatewayStorage.NewStorage(db, fsS)
	require.NoError(t, err)
	userS, err := users.NewStorage(db, fsS, &storage.AuthConfig{})
	require.NoError(t, err)

	var deviceCa *DeviceCa
	if len(org) > 0 {
		caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		caKeyDer, err := x509.MarshalECPrivateKey(caKey)
		require.NoError(t, err)
		caKeyPem := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: caKeyDer})

		caTemplate := x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject: pkix.Name{
				CommonName:         "test-ca",
				OrganizationalUnit: []string{"test-ou"},
			},
			NotBefore:             time.Now(),
			NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
		}
		caCertDer, err := x509.CreateCertificate(rand.Reader, &caTemplate, &caTemplate, &caKey.PublicKey, caKey)
		require.NoError(t, err)
		caCertPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCertDer})
		caCert, err := x509.ParseCertificate(caCertDer)
		require.NoError(t, err)

		require.NoError(t, fsS.Certs.WriteFile(storage.CertsDeviceCaKeyFile, caKeyPem))
		require.NoError(t, fsS.Certs.WriteFile(storage.CertsDeviceCaPemFile, caCertPem))
		require.NoError(t, fsS.Certs.WriteFile(storage.CertsRootPemFile, caCertPem)) // doesn't matter for tests, just needs to exist

		// --- Create a tls.crt cert signed by the CA ---
		tlsTemplate := x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject: pkix.Name{
				CommonName:   "localhost",
				Organization: []string{"TestOrg"},
			},
			DNSNames:    []string{"localhost"},
			NotBefore:   time.Now(),
			NotAfter:    time.Now().Add(365 * 24 * time.Hour),
			KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		tlsKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		tlsCertDER, err := x509.CreateCertificate(rand.Reader, &tlsTemplate, caCert, &tlsKey.PublicKey, caKey)
		require.NoError(t, err)
		tlsCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsCertDER})
		require.NoError(t, fsS.Certs.WriteFile(storage.CertsTlsPemFile, tlsCertPEM))

		deviceCa, err = LoadDeviceCa(fsS, ":8443")
		require.NoError(t, err)
		require.NotNil(t, deviceCa)
	}

	log, err := context.InitLogger("debug")
	require.NoError(t, err)
	ctx = CtxWithLog(ctx, log)

	e := server.NewEchoServer()
	u := &users.User{
		Username:      "root",
		AllowedScopes: 0,
	}
	RegisterHandlers(e, deviceCa, apiS, userS, &testAuthProvider{user: u})

	tc := testClient{
		t:   t,
		ctx: ctx,
		fs:  fsS,
		api: apiS,
		gw:  gwS,
		u:   u,
		e:   e,

		users: userS,
	}
	return &tc
}

func TestApiVersionHeader(t *testing.T) {
	tc := NewTestClient(t)

	prevVersion := version.Version
	t.Cleanup(func() {
		version.Version = prevVersion
	})
	version.Version = "test-version"

	tc.u.AllowedScopes = users.ScopeDevicesR
	req := httptest.NewRequest(http.MethodGet, "/v1/devices", nil)
	tc.marshalHeaders(nil, req)
	rec := tc.Do(req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "test-version", rec.Header().Get(versionHeader))
}

func TestApiDeviceList(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/devices", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR

	// No devices
	data := tc.GET("/devices", 200)
	var devices []apiStorage.DeviceListItem
	require.NoError(t, json.Unmarshal(data, &devices))
	require.Empty(t, devices)

	// two devices with different last seen times
	_, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)
	time.Sleep(1 * time.Second)
	_, err = tc.gw.DeviceCreate("test-device-2", "cert2")
	require.NoError(t, err)

	data = tc.GET("/devices", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	require.Len(t, devices, 2)
	// default sort is name-asc (name, uuid)
	assert.Equal(t, "test-device-1", devices[0].Uuid)
	assert.Equal(t, "test-device-2", devices[1].Uuid)

	// test sorting
	data = tc.GET("/devices?order-by=last-seen-asc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-1", devices[0].Uuid)
	assert.Equal(t, "test-device-2", devices[1].Uuid)
	data = tc.GET("/devices?order-by=last-seen-desc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)
	data = tc.GET("/devices?order-by=created-at-desc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)
	data = tc.GET("/devices?order-by=name-desc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)
	data = tc.GET("/devices?order-by=uuid-desc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)

	// test pagination Link headers
	req := httptest.NewRequest(http.MethodGet, "/v1/devices?limit=1&order-by=name-asc", nil)
	rec := tc.Do(req)
	require.Equal(t, 200, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &devices))
	require.Len(t, devices, 1)
	linkHeader := rec.Header().Get("Link")
	assert.Contains(t, linkHeader, `rel="first"`)
	assert.Contains(t, linkHeader, `rel="next"`)
	assert.Contains(t, linkHeader, `rel="last"`)
	assert.Contains(t, linkHeader, "offset=1")

	// last page — no "next" link
	req = httptest.NewRequest(http.MethodGet, "/v1/devices?limit=1&offset=1&order-by=name-asc", nil)
	rec = tc.Do(req)
	require.Equal(t, 200, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &devices))
	require.Len(t, devices, 1)
	linkHeader = rec.Header().Get("Link")
	assert.Contains(t, linkHeader, `rel="first"`)
	assert.NotContains(t, linkHeader, `rel="next"`)
	assert.Contains(t, linkHeader, `rel="last"`)

	// Set device name to override the uuid sort.
	tc.u.AllowedScopes = users.ScopeDevicesRU
	tc.PATCH("/devices/test-device-2/labels", 200,
		`{"upserts":{"name":"test-device-3"}}`, "content-type", "application/json")
	// Device with name before device without name.
	data = tc.GET("/devices?order-by=name-asc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)
	data = tc.GET("/devices?order-by=name-desc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)
	// Order by UUID is not affected
	data = tc.GET("/devices?order-by=uuid-asc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-1", devices[0].Uuid)
	assert.Equal(t, "test-device-2", devices[1].Uuid)

	tc.PATCH("/devices/test-device-1/labels", 200,
		`{"upserts":{"name":"test-device-1"}}`, "content-type", "application/json")
	// Both devices have a name - order restored.
	data = tc.GET("/devices?order-by=name-asc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-1", devices[0].Uuid)
	assert.Equal(t, "test-device-2", devices[1].Uuid)
	data = tc.GET("/devices?order-by=name-desc", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	assert.Equal(t, "test-device-2", devices[0].Uuid)
	assert.Equal(t, "test-device-1", devices[1].Uuid)

}

func TestApiDeviceGet(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/devices/foo", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR

	_ = tc.GET("/devices/does-not-exist", 404)

	_, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)
	_, err = tc.gw.DeviceCreate("test-device-2", "cert2")
	require.NoError(t, err)

	data := tc.GET("/devices/test-device-1", 200)
	var device apiStorage.Device
	require.NoError(t, json.Unmarshal(data, &device))
	assert.Equal(t, "test-device-1", device.Uuid)
	assert.Equal(t, "cert1", device.Cert)

	data = tc.GET("/devices/test-device-2", 200)
	require.NoError(t, json.Unmarshal(data, &device))
	assert.Equal(t, "test-device-2", device.Uuid)
	assert.Equal(t, "cert2", device.Cert)

	// Test sys-info files
	require.NoError(t, tc.fs.Devices.WriteFile("test-device-1", storage.AktomlFile, "test-aktoml"))
	require.NoError(t, tc.fs.Devices.WriteFile("test-device-1", storage.NetInfoFile, "netinfo"))
	require.NoError(t, tc.fs.Devices.WriteFile("test-device-1", storage.HwInfoFile, "lshw"))
	data = tc.GET("/devices/test-device-1", 200)
	require.NoError(t, json.Unmarshal(data, &device))
	require.Equal(t, "test-aktoml", device.Aktoml)
	require.Equal(t, "netinfo", device.NetInfo)
	require.Equal(t, "lshw", device.HwInfo)

}

func TestApiDeviceLabelsPatch(t *testing.T) {
	tc := NewTestClient(t)
	_, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)
	_, err = tc.gw.DeviceCreate("test-device-2", "cert2")
	require.NoError(t, err)

	headers := []string{"content-type", "application/json"}
	data := `{"upserts":{"name":"test","foo":"bar"}}`
	tc.PATCH("/devices/test-device-1/labels", 403, data, headers...)
	tc.GET("/known-labels/devices", 403)
	tc.GET("/known-labels/device-groups", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR
	tc.PATCH("/devices/test-device-1/labels", 403, data, headers...)

	var labels, groups []string
	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/devices", 200), &labels))
	assert.Equal(t, []string{"name", "group"}, labels)
	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/device-groups", 200), &groups))
	assert.Equal(t, []string{}, groups)

	tc.u.AllowedScopes = users.ScopeDevicesRU
	tc.PATCH("/devices/test-device-1/labels", 200, data, headers...)

	var device apiStorage.Device
	require.NoError(t, json.Unmarshal(tc.GET("/devices/test-device-1", 200), &device))
	assert.Equal(t, "test", device.Labels["name"])
	assert.Equal(t, "bar", device.Labels["foo"])

	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/devices", 200), &labels))
	assert.Equal(t, []string{"name", "group", "foo"}, labels)

	data = `{"upserts":{"bar":"baz","group":"test"},"deletes":["foo"]}}`
	tc.PATCH("/devices/test-device-1/labels", 200, data, headers...)

	device = apiStorage.Device{}
	require.NoError(t, json.Unmarshal(tc.GET("/devices/test-device-1", 200), &device))
	assert.Equal(t, "test", device.Labels["name"])
	assert.Empty(t, device.Labels["foo"])
	assert.Equal(t, "baz", device.Labels["bar"])

	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/devices", 200), &labels))
	assert.Equal(t, []string{"name", "group", "bar", "foo"}, labels)
	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/device-groups", 200), &groups))
	assert.Equal(t, []string{"test"}, groups)

	data = `Bad JSON`
	tc.PATCH("/devices/test-device-1/labels", 400, data, headers...)
	data = `{"upserts":{"label-name-too-long-should-fail":"foo"}}`
	tc.PATCH("/devices/test-device-1/labels", 400, data, headers...)
	data = `{"upserts":{"foo":"label-value-too-long-should-also-fail-but-its-allowed-length-limit-is-much-much-higher"}}`
	tc.PATCH("/devices/test-device-1/labels", 400, data, headers...)
	data = `{"upserts":{"special+name":"baz"}}`
	tc.PATCH("/devices/test-device-1/labels", 400, data, headers...)
	data = `{"upserts":{"foo":"special&value"}}`
	tc.PATCH("/devices/test-device-1/labels", 400, data, headers...)

	// Duplicates are not allowed for a "name" label, but allowed for other labels.
	// Note that label names are lowercase only i.e. there can be a label "name" but not "Name".
	data = `{"upserts":{"name":"test"}}`
	tc.PATCH("/devices/test-device-2/labels", 409, data, headers...)
	data = `{"upserts":{"name":"test2","bar":"baz","group":"test"}}`
	tc.PATCH("/devices/test-device-2/labels", 200, data, headers...)
	data = `{"upserts":{"name":"test-2","group":"other"}}`
	tc.PATCH("/devices/test-device-2/labels", 200, data, headers...)

	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/devices", 200), &labels))
	assert.Equal(t, []string{"name", "group", "bar", "foo"}, labels)
	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/device-groups", 200), &groups))
	assert.Equal(t, []string{"other", "test"}, groups)

	// Unlike label names which are remembered forever, group names are forgotten when no device belong to them.
	data = `{"upserts":{"group":"new"}}`
	tc.PATCH("/devices/test-device-2/labels", 200, data, headers...)
	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/device-groups", 200), &groups))
	assert.Equal(t, []string{"new", "test"}, groups)

	// Group names can also go from the group configs stored in the file system.
	// These are always returned, even if the underlying config was effectively zeroed, as we still keep config history.
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("test", "anything", "", ""))
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("cfg", "anything", "bob", "regular reason"))
	require.NoError(t, tc.fs.Configs.WriteGroupConfig("ok", "", "alice", "test:colon:in:reason"))
	require.NoError(t, json.Unmarshal(tc.GET("/known-labels/device-groups", 200), &groups))
	assert.Equal(t, []string{"cfg", "new", "ok", "test"}, groups)
}

func TestApiDeviceLabelsPut(t *testing.T) {
	tc := NewTestClient(t)
	_, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)
	_, err = tc.gw.DeviceCreate("test-device-2", "cert2")
	require.NoError(t, err)

	headers := []string{"content-type", "application/json"}
	data := `{"foo":"bar", "name":"test"}`
	tc.PUT("/devices/test-device-1/labels", 403, data, headers...)
	tc.u.AllowedScopes = users.ScopeDevicesR
	tc.PUT("/devices/test-device-1/labels", 403, data, headers...)
	tc.u.AllowedScopes = users.ScopeDevicesRU
	tc.PUT("/devices/test-device-1/labels", 200, data, headers...)

	var device apiStorage.Device
	require.NoError(t, json.Unmarshal(tc.GET("/devices/test-device-1", 200), &device))
	assert.Equal(t, "bar", device.Labels["foo"])
	assert.Equal(t, "test", device.Labels["name"])

	// Duplicates are not allowed for a "name" label, but allowed for other labels.
	tc.PUT("/devices/test-device-2/labels", 409, data, headers...)
	data = `{"foo":"bar"}`
	tc.PUT("/devices/test-device-2/labels", 200, data, headers...)
	device = apiStorage.Device{}
	require.NoError(t, json.Unmarshal(tc.GET("/devices/test-device-2", 200), &device))
	assert.Equal(t, "bar", device.Labels["foo"])
	assert.Empty(t, device.Labels["name"])

	data = `{"name":"test2"}`
	tc.PUT("/devices/test-device-2/labels", 200, data, headers...)
	device = apiStorage.Device{}
	require.NoError(t, json.Unmarshal(tc.GET("/devices/test-device-2", 200), &device))
	assert.Empty(t, device.Labels["foo"])
	assert.Equal(t, "test2", device.Labels["name"])
}

func TestApiAppsStates(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/devices/test-device-1/apps-states", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR

	_ = tc.GET("/devices/test-device-1/apps-states", 404)

	d, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)

	state1 := storage.AppsStates{
		DeviceTime: "1",
	}
	stateBytes, err := json.Marshal(state1)
	require.NoError(t, err)
	require.NoError(t, d.SaveAppsStates(string(stateBytes)))

	state2 := storage.AppsStates{
		DeviceTime: "2",
	}
	stateBytes, err = json.Marshal(state2)
	require.NoError(t, err)
	require.NoError(t, d.SaveAppsStates(string(stateBytes)))

	res := tc.GET("/devices/test-device-1/apps-states", 200)
	var statesResp AppsStatesResp
	require.NoError(t, json.Unmarshal(res, &statesResp))
	require.Len(t, statesResp.AppsStates, 2)

	require.Equal(t, "1", statesResp.AppsStates[1].DeviceTime)
	require.Equal(t, "2", statesResp.AppsStates[0].DeviceTime)
}

func TestApiDeviceUpdateEvents(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/devices/foo/updates", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR

	_ = tc.GET("/devices/updates/does-not-exist", 404)

	d, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)

	data := tc.GET("/devices/test-device-1/updates", 200)
	var updates []string
	require.NoError(t, json.Unmarshal(data, &updates))
	require.Empty(t, updates)

	events := generateUpdateEvents("uuid-1", "first", 2)
	require.NoError(t, d.ProcessEvents(events))
	events = generateUpdateEvents("uuid-2", "second", 3)
	require.NoError(t, d.ProcessEvents(events))

	data = tc.GET("/devices/test-device-1/updates", 200)
	require.NoError(t, json.Unmarshal(data, &updates))
	require.Len(t, updates, 2)

	data = tc.GET("/devices/test-device-1/updates/"+updates[0], 200)
	require.NoError(t, json.Unmarshal(data, &events))
	assert.Equal(t, "second", events[0].Event.Details)

	data = tc.GET("/devices/test-device-1/updates/"+updates[1], 200)
	require.NoError(t, json.Unmarshal(data, &events))
	assert.Equal(t, "first", events[1].Event.Details)

	_ = tc.GET("/devices/test-device-1/updates/doesnoexist", 404)
}

func TestApiUpdateList(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/updates", 403)
	tc.u.AllowedScopes = users.ScopeUpdatesR

	updateNames := func(data []byte) []string {
		var updates []apiStorage.Update
		require.NoError(t, json.Unmarshal(data, &updates))
		names := make([]string, len(updates))
		for i, u := range updates {
			require.NotZero(t, u.UploadedAt)
			names[i] = u.Name
		}
		return names
	}

	require.NoError(t, tc.api.InsertUpdate("tag1", "update1", "user1"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1", "rollout1", "foo"))

	require.NoError(t, tc.api.InsertUpdate("tag1", "update2", "user1"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update2", "rollout1", "foo"))

	require.NoError(t, tc.api.InsertUpdate("tag2", "update1-2", "user1"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1-2", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update3-2", "rollout1", "foo"))

	data := tc.GET("/updates", 200)
	assert.Equal(t, []string{"update1", "update2", "update1-2"}, updateNames(data))

	data = tc.GET("/updates?tag=tag1", 200)
	assert.Equal(t, []string{"update1", "update2"}, updateNames(data))
	data = tc.GET("/updates?tag=tag2", 200)
	assert.Equal(t, []string{"update1-2"}, updateNames(data))
	data = tc.GET("/updates?tag=tag4", 200) // tag not exists
	assert.Equal(t, []string{}, updateNames(data))

	// Synthetic tag validation - create a bad tag on disk - request must still return 404
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update42", "rollout1", "foo"))
	tc.GET("/updates?tag=bad^tag", 404)
	tc.GET("/updates?tag=main%2Bdev", 404)
}

func TestApiUpdateDelete(t *testing.T) {
	tc := NewTestClient(t)

	// Seed an update with an on-disk directory.
	require.NoError(t, tc.api.InsertUpdate("tag1", "update1", "user1"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1", "rollout1", "foo"))

	// No permission / wrong scope.
	tc.DELETE("/updates/update1", 403)
	tc.u.AllowedScopes = users.ScopeUpdatesRU
	tc.DELETE("/updates/update1", 403)

	tc.u.AllowedScopes = users.ScopeUpdatesD

	// 404 for a non-existent update.
	tc.DELETE("/updates/no-such-update", 404)

	// Synthetic tag/update validation must still return 404.
	tc.DELETE("/updates/update=bad", 404)

	updatesDir := tc.fs.Config.UpdatesDir()

	// Successful delete removes both the DB row and the on-disk directory.
	tc.DELETE("/updates/update1", 204)
	updates, err := tc.api.ListUpdates("tag1")
	require.NoError(t, err)
	assert.Empty(t, updates)
	_, err = os.Stat(filepath.Join(updatesDir, "update1"))
	assert.True(t, os.IsNotExist(err))

	// Deleting an update that a device is assigned to is a conflict.
	require.NoError(t, tc.api.InsertUpdate("tag2", "update2", "user1"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update2", "rollout1", "foo"))
	d, err := tc.gw.DeviceCreate("dev1", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))
	_, err = tc.api.SetUpdateName("tag2", "update2", []string{"dev1"}, nil)
	require.NoError(t, err)

	tc.DELETE("/updates/update2", 409)

	// The update and its directory survive the rejected delete.
	updates, err = tc.api.ListUpdates("tag2")
	require.NoError(t, err)
	require.Len(t, updates, 1)
	_, err = os.Stat(filepath.Join(updatesDir, "update2"))
	require.NoError(t, err)
}

func TestApiRolloutList(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/updates/update/rollouts", 403)
	tc.u.AllowedScopes = users.ScopeUpdatesR

	s := func(data []byte) string {
		return strings.TrimSpace(string(data))
	}

	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1", "rollout2", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1b", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update2", "rollout4", "foo"))

	data := tc.GET("/updates/update1/rollouts", 200)
	assert.Equal(t, `["rollout1","rollout2"]`, s(data))
	data = tc.GET("/updates/update1b/rollouts", 200)
	assert.Equal(t, `["rollout1"]`, s(data))
	data = tc.GET("/updates/update2/rollouts", 200)
	assert.Equal(t, `["rollout4"]`, s(data))

	// Synthetic tag/update validation - create a bad tag/update on disk - request must still return 404
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update42", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update=bad", "rollout1", "foo"))
	tc.GET("/updates/update=bad/rollouts", 404)
}

func TestApiRolloutGet(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/updates/update/rollouts/rolling", 403)
	tc.u.AllowedScopes = users.ScopeUpdatesR

	tc.GET("/updates/update/rollouts/rocks", 404)

	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update1", "rollout1", `{"uuids":["123","xyz"]}`))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update2", "rollout2", `{"groups":["test","dev"]}`))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update", "rollout", `{"uuids":["uh"],"groups":["oh"]}`))

	var r Rollout
	data := tc.GET("/updates/update1/rollouts/rollout1", 200)
	require.NoError(t, json.Unmarshal(data, &r))
	assert.Equal(t, []string{"123", "xyz"}, r.Uuids)
	assert.False(t, r.Commit)

	data = tc.GET("/updates/update2/rollouts/rollout2", 200)
	require.NoError(t, json.Unmarshal(data, &r))
	assert.Equal(t, []string{"test", "dev"}, r.Groups)
	assert.False(t, r.Commit)

	tc.GET("/updates/update2/rollouts/rollout3", 404) // rollout not exists
	tc.GET("/updates/update3/rollouts/rollout1", 404) // update not exists
	data = tc.GET("/updates/update/rollouts/rollout", 200)
	require.NoError(t, json.Unmarshal(data, &r))
	assert.Equal(t, []string{"uh"}, r.Uuids)
	assert.Equal(t, []string{"oh"}, r.Groups)
	assert.False(t, r.Commit)

	// Synthetic tag/update/rollout validation - create a bad tag/update/rollout on disk - request must still return 404
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update42", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update=bad", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update", "omg+", "foo"))
	tc.GET("/updates/update=bad/rollouts/rollout1", 404)
	tc.GET("/updates/update/rollouts/omg+", 404)
	for _, name := range []string{".", "..", strings.Repeat("a", 81)} {
		body := tc.GET("/updates/update/rollouts/"+name, http.StatusNotFound)
		require.Contains(t, string(body), "Rollout name must match")
	}
}

func TestApiRolloutPut(t *testing.T) {
	tc := NewTestClient(t)
	tc.PUT("/updates/update/rollouts/rolling", 403, "{}")
	tc.u.AllowedScopes = users.ScopeUpdatesRU

	tc.PUT("/updates/update/rollouts/rocks", 400, "{")
	tc.PUT("/updates/update/rollouts/rocks", 400, "{}")

	require.NoError(t, tc.fs.Updates.Ostree.WriteFile("update1", "foo", "bar"))
	require.NoError(t, tc.api.InsertUpdate("tag1", "update1", "user1"))
	require.NoError(t, tc.fs.Updates.Ostree.WriteFile("update2", "foo", "bar"))
	require.NoError(t, tc.api.InsertUpdate("tag2", "update2", "user1"))
	d, err := tc.gw.DeviceCreate("ci1", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag1", "", ""))
	d, err = tc.gw.DeviceCreate("ci2", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag1", "", ""))
	d, err = tc.gw.DeviceCreate("ci3", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))
	d, err = tc.gw.DeviceCreate("ci4", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))
	d, err = tc.gw.DeviceCreate("prod1", "cert2")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))
	d, err = tc.gw.DeviceCreate("prod2", "cert2")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))
	d, err = tc.gw.DeviceCreate("prod3", "cert2")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))
	d, err = tc.gw.DeviceCreate("prod4", "cert2")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag3", "", ""))

	grp1 := "grp1"
	require.NoError(t, tc.api.PatchDeviceLabels(map[string]*string{"group": &grp1}, []string{"prod3", "prod4", "ci4"}))

	tc.PUT("/updates/update1/rollouts/rocks", 202,
		`{"uuids":["ci1","ci2","ci3"]}`, "content-type", "application/json")
	tc.PUT("/updates/update1/rollouts/rocks", 409,
		`{"uuids":["ci1"]}`, "content-type", "application/json")
	tc.PUT("/updates/update2/rollouts/rocks", 202,
		`{"uuids":["prod2"],"groups":["grp1"]}`, "content-type", "application/json")
	tc.PUT("/updates/update1b/rollouts/rocks", 404,
		`{"uuids":["prod2"],"groups":["grp1"]}`, "content-type", "application/json")

	s := func(data []byte) string {
		return strings.TrimSpace(string(data))
	}
	// Wait for the async rollout commit to land, then assert the exact state so
	// a failure pinpoints the differing rollout/device instead of a generic
	// "condition never satisfied" timeout.
	committed := func() bool {
		return strings.Contains(s(tc.GET("/updates/update1/rollouts/rocks", 200)), `"committed":true`) &&
			strings.Contains(s(tc.GET("/updates/update2/rollouts/rocks", 200)), `"committed":true`)
	}
	require.Eventually(t, committed, 10*time.Second, 20*time.Millisecond)

	var r Rollout
	data := tc.GET("/updates/update1/rollouts/rocks", 200)
	require.NoError(t, json.Unmarshal(data, &r))
	assert.NotZero(t, r.CreatedAt, string(data))
	assert.Equal(t, []string{"ci1", "ci2", "ci3"}, r.Uuids)
	assert.True(t, r.Commit)

	data = tc.GET("/updates/update2/rollouts/rocks", 200)
	require.NoError(t, json.Unmarshal(data, &r))
	assert.NotZero(t, r.CreatedAt, string(data))
	assert.Equal(t, []string{"prod2"}, r.Uuids)
	assert.Equal(t, []string{"grp1"}, r.Groups)
	assert.Equal(t, []string{"ci4", "prod2", "prod3"}, r.Effect)
	assert.True(t, r.Commit)

	dev, err := tc.api.DeviceGet("ci1")
	require.NoError(t, err)
	assert.Equal(t, "update1", dev.UpdateName)
	dev, err = tc.api.DeviceGet("ci2")
	require.NoError(t, err)
	assert.Equal(t, "update1", dev.UpdateName)
	dev, err = tc.api.DeviceGet("prod1")
	require.NoError(t, err)
	assert.Empty(t, dev.UpdateName)
	dev, err = tc.api.DeviceGet("prod2")
	require.NoError(t, err)
	assert.Equal(t, "update2", dev.UpdateName)
	dev, err = tc.api.DeviceGet("prod3")
	require.NoError(t, err)
	assert.Equal(t, "update2", dev.UpdateName)

	// Synthetic tag/update/rollout validation - create a bad tag/update/rollout on disk - request must still return 404
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update42", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update=bad", "rollout1", "foo"))
	require.NoError(t, tc.fs.Updates.Rollouts.WriteFile("update", "omg+", "foo"))
	tc.PUT("/updates/update=bad/rollouts/gogogo", 404, "foo")
	tc.PUT("/updates/update/rollouts/omg+", 404, "foo")
}

func TestApiRolloutDaemon(t *testing.T) {
	tc := NewTestClient(t)

	db, err := apiStorage.NewDb(filepath.Join(t.TempDir(), apiStorage.DbFile))
	require.NoError(t, err)
	usersS, err := users.NewStorage(db, tc.fs, nil)
	require.NoError(t, err)
	daemons := daemons.New(tc.ctx, tc.api, usersS, daemons.WithRolloverInterval(20*time.Millisecond))

	defer daemons.Shutdown()
	tc.u.AllowedScopes = users.ScopeUpdatesR

	require.NoError(t, tc.fs.Updates.Ostree.WriteFile("update1", "foo", "bar"))
	require.NoError(t, tc.fs.Updates.Ostree.WriteFile("update2", "foo", "bar"))
	d, err := tc.gw.DeviceCreate("ci1", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag1", "", ""))
	d, err = tc.gw.DeviceCreate("prod1", "cert2")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag2", "", ""))

	rollout := func(data []byte) Rollout {
		var r Rollout
		require.NoError(t, json.Unmarshal(data, &r))
		return r
	}

	// Emulate a non-committed rollout (file present, database not updated).
	require.NoError(t, tc.api.CreateRollout("tag1", "update1", "roll1", Rollout{Uuids: []string{"ci1"}, CreatedAt: time.Now().Unix()}))
	require.NoError(t, tc.api.CreateRollout("tag2", "update2", "roll2", Rollout{Uuids: []string{"prod1"}, CreatedAt: time.Now().Unix()}))

	// Before the watchdog daemon processing, rollouts are not yet committed.
	data := tc.GET("/updates/update1/rollouts/roll1", 200)
	assert.Equal(t, []string{"ci1"}, rollout(data).Uuids)
	assert.False(t, rollout(data).Commit)
	assert.NotZero(t, rollout(data).CreatedAt)
	data = tc.GET("/updates/update2/rollouts/roll2", 200)
	assert.Equal(t, []string{"prod1"}, rollout(data).Uuids)
	assert.False(t, rollout(data).Commit)
	dev, err := tc.api.DeviceGet("ci1")
	require.NoError(t, err)
	assert.Empty(t, dev.UpdateName)
	dev, err = tc.api.DeviceGet("prod1")
	require.NoError(t, err)
	assert.Empty(t, dev.UpdateName)

	daemons.Start()
	// After the watchdog daemon processing, rollouts are committed.
	require.Eventually(t, func() bool {
		d1 := tc.GET("/updates/update1/rollouts/roll1", 200)
		r1 := rollout(d1)
		d2 := tc.GET("/updates/update2/rollouts/roll2", 200)
		r2 := rollout(d2)
		dev1, err1 := tc.api.DeviceGet("ci1")
		dev2, err2 := tc.api.DeviceGet("prod1")
		return r1.Commit && r2.Commit &&
			r1.CreatedAt != 0 && r2.CreatedAt != 0 &&
			err1 == nil && dev1.UpdateName == "update1" &&
			err2 == nil && dev2.UpdateName == "update2"
	}, 10*time.Second, 20*time.Millisecond)
}

func TestApiUpdateTail(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/updates/update1/tail", 403)
	tc.u.AllowedScopes = users.ScopeUpdatesR

	d, err := tc.gw.DeviceCreate("test-device-1", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag1", "", ""))
	d, err = tc.gw.DeviceCreate("test-device-2", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag1", "", ""))
	d, err = tc.gw.DeviceCreate("test-device-3", "cert1")
	require.NoError(t, err)
	require.NoError(t, d.CheckIn("", "tag1", "", ""))
	_, err = tc.api.SetUpdateName("tag1", "update1", []string{"test-device-1", "test-device-2"}, nil)
	require.NoError(t, err)

	d1, err := tc.gw.DeviceGet("test-device-1")
	require.NoError(t, err)
	d2, err := tc.gw.DeviceGet("test-device-2")
	require.NoError(t, err)
	d3, err := tc.gw.DeviceGet("test-device-3")
	require.NoError(t, err)

	// Emulate a real HTTP client holding connection - something a test client apparently does not do.
	ctx, cancel := context.WithCancel(tc.ctx)
	tc.ctx = ctx

	// Before any events appear, check the correct error event is received.
	done := make(chan bool)
	rec := tc.DoAsync(httptest.NewRequest(http.MethodGet, "/v1/updates/update1/tail", nil), done)
	expectedStream := `event: error
id: 0
retry: 1000
data: No rollout logs for this update yet.

`
	// The server closes this stream itself after the error event.
	tc.waitDone(done)
	require.Equal(t, 200, rec.Code())
	require.Equal(t, expectedStream, rec.BodyString())

	events := generateUpdateEvents("uuid-1", "first", 1)
	require.NoError(t, d1.ProcessEvents(events))
	events = generateUpdateEvents("uuid-2", "second", 1)
	require.NoError(t, d2.ProcessEvents(events))
	events = generateUpdateEvents("uuid-3", "third", 1)
	require.NoError(t, d3.ProcessEvents(events))

	// Check that the original response did not change, meaning that it was closed by server.
	require.Equal(t, expectedStream, rec.BodyString())

	// rec1 is plain request, rec2 is request with resumption.
	done1 := make(chan bool)
	rec1 := tc.DoAsync(httptest.NewRequest(http.MethodGet, "/v1/updates/update1/tail", nil), done1)
	done2 := make(chan bool)
	req2 := httptest.NewRequest(http.MethodGet, "/v1/updates/update1/tail", nil)
	req2.Header.Add("Last-Event-ID", "1")
	rec2 := tc.DoAsync(req2, done2)

	requireBody := func(r *safeRecorder, expected string) {
		require.Eventually(t, func() bool { return r.BodyString() == expected },
			5*time.Second, 5*time.Millisecond)
	}

	// A previous error line should not appear in the new response.
	expectedStream1 := `event: log
id: 1
data: {"uuid":"test-device-1","correlationId":"uuid-1","target-name":"intel-corei7-64-lmp-23","status":"Download started","deviceTime":"2023-12-12T12:00:00"}

`
	expectedStream2 := `event: log
id: 2
data: {"uuid":"test-device-2","correlationId":"uuid-2","target-name":"intel-corei7-64-lmp-23","status":"Download started","deviceTime":"2023-12-12T12:00:00"}

`
	expectedStream1 += expectedStream2
	requireBody(rec1, expectedStream1)
	require.Equal(t, 200, rec1.Code())
	requireBody(rec2, expectedStream2)
	require.Equal(t, 200, rec2.Code())

	// Write to the file and check the new response bytes within the same connections.
	events = generateUpdateEvents("uuid-1", "forth", 1)
	require.NoError(t, d1.ProcessEvents(events))
	expectedStreamX := `event: log
id: 3
data: {"uuid":"test-device-1","correlationId":"uuid-1","target-name":"intel-corei7-64-lmp-23","status":"Download started","deviceTime":"2023-12-12T12:00:00"}

`
	expectedStream1 += expectedStreamX
	expectedStream2 += expectedStreamX
	requireBody(rec1, expectedStream1)
	requireBody(rec2, expectedStream2)
	tc.assertNotDone(done1)
	tc.assertNotDone(done2)

	// keepalive test
	saved := keepaliveResponseInterval.Load()
	keepaliveResponseInterval.Store(50 * time.Millisecond)
	defer keepaliveResponseInterval.Store(saved)
	done3 := make(chan bool)
	rec3 := tc.DoAsync(httptest.NewRequest(http.MethodGet, "/v1/updates/update1/tail", nil), done3)
	expectedStream3 := expectedStream1 + keepaliveResponseText + keepaliveResponseText
	requireBody(rec3, expectedStream3)
	require.Equal(t, 200, rec3.Code())
	require.NoError(t, d1.ProcessEvents(events))
	expectedStreamY := strings.Replace(expectedStreamX, "id: 3", "id: 4", 1)
	require.Eventually(t, func() bool {
		return strings.Contains(rec3.BodyString(), expectedStreamY+keepaliveResponseText)
	}, 5*time.Second, 5*time.Millisecond)
	tc.assertNotDone(done3)

	cancel() // This is where we disconnect, closing all holding handlers.
	tc.waitDone(done1)
	tc.waitDone(done2)
	tc.waitDone(done3)

	// TODO: Add rollout tail tests
}

func TestApiDeviceCreate(t *testing.T) {
	tc := NewTestClientWithCA(t, "test-ou")
	tc.u.AllowedScopes = users.ScopeDevicesC

	// Generate device key and CSR
	devKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	devCsrTemplate := x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:         "test-uuid-1",
			OrganizationalUnit: []string{"test-ou"},
		},
	}
	devCsrDER, err := x509.CreateCertificateRequest(rand.Reader, &devCsrTemplate, devKey)
	require.NoError(t, err)
	devCsrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: devCsrDER})

	// Create device via API
	req := DeviceCreateRequest{
		Uuid:       "test-uuid-1",
		Name:       "test-device",
		Group:      "",
		HardwareId: "hwid-1",
		Csr:        string(devCsrPEM),
	}
	body, err := json.Marshal(req)
	require.NoError(t, err)
	resp := tc.POST("/devices", http.StatusCreated, bytes.NewReader(body), "content-type", "application/json")
	tc.POST("/devices", http.StatusConflict, bytes.NewReader(body), "content-type", "application/json")

	time.Sleep(500 * time.Millisecond) // Ensure any previous rate limit buckets are reset
	var devResp DeviceCreateResponse
	require.NoError(t, json.Unmarshal(resp, &devResp))
	assert.Contains(t, devResp.RootCrt, "BEGIN CERTIFICATE")
	assert.Contains(t, devResp.ClientPem, "BEGIN CERTIFICATE")
	assert.Contains(t, devResp.SotaToml, "compose_apps_proxy = \"")

	// Try an alternative OU
	devCsrTemplate = x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:         "test-uuid-2",
			OrganizationalUnit: []string{"something-else"},
		},
	}
	devCsrDER, err = x509.CreateCertificateRequest(rand.Reader, &devCsrTemplate, devKey)
	require.NoError(t, err)
	devCsrPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: devCsrDER})
	req = DeviceCreateRequest{
		Uuid:       "test-uuid-2",
		Name:       "test-devic",
		Group:      "",
		HardwareId: "hwid-1",
		Csr:        string(devCsrPEM),
	}
	body, err = json.Marshal(req)
	require.NoError(t, err)
	tc.POST("/devices", http.StatusCreated, bytes.NewReader(body), "content-type", "application/json")

	// Test rate limiting by sending rapid requests: 1st should conflict (duplicate), next should be rate limited
	time.Sleep(500 * time.Millisecond) // Ensure any previous rate limit buckets are reset
	tc.POST("/devices", http.StatusConflict, bytes.NewReader(body), "content-type", "application/json")
	tc.POST("/devices", http.StatusTooManyRequests, bytes.NewReader(body), "content-type", "application/json")
}

func TestApiDeviceDelete(t *testing.T) {
	tc := NewTestClient(t)

	// Create a device
	_, err := tc.gw.DeviceCreate("del-device", "cert")
	require.NoError(t, err)

	// No permission
	tc.DELETE("/devices/del-device", 403)

	// Wrong scope
	tc.u.AllowedScopes = users.ScopeDevicesR
	tc.DELETE("/devices/del-device", 403)

	// With delete scope
	tc.u.AllowedScopes = users.ScopeDevicesD

	// 404 for non-existent device
	tc.DELETE("/devices/no-such-device", 404)

	// Successful delete
	tc.DELETE("/devices/del-device", 204)

	// Verify device is gone
	tc.u.AllowedScopes = users.ScopeDevicesR
	tc.GET("/devices/del-device", 404)
}

func TestApiDeviceUndeny(t *testing.T) {
	tc := NewTestClient(t)

	// Create and delete a device.
	_, err := tc.gw.DeviceCreate("restore-device", "cert")
	require.NoError(t, err)
	tc.u.AllowedScopes = users.ScopeDevicesD
	tc.DELETE("/devices/restore-device", 204)

	// No permission / wrong scope cannot remove from denied list.
	tc.u.AllowedScopes = 0
	tc.DELETE("/denied-devices/restore-device", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR
	tc.DELETE("/denied-devices/restore-device", 403)

	// With delete scope: removing an unknown device is a 404.
	tc.u.AllowedScopes = users.ScopeDevicesD
	tc.DELETE("/denied-devices/no-such-device", 404)

	// Removing an already-active device is also a 404.
	_, err = tc.gw.DeviceCreate("active-device", "cert2")
	require.NoError(t, err)
	tc.DELETE("/denied-devices/active-device", 404)

	// Successful removal from denied list.
	tc.DELETE("/denied-devices/restore-device", 204)

	// The device is visible again.
	tc.u.AllowedScopes = users.ScopeDevicesR
	tc.GET("/devices/restore-device", 200)
}

func TestApiDeniedDevicesList(t *testing.T) {
	tc := NewTestClient(t)
	tc.GET("/denied-devices", 403)
	tc.u.AllowedScopes = users.ScopeDevicesR

	// No denied devices.
	data := tc.GET("/denied-devices", 200)
	var uuids []string
	require.NoError(t, json.Unmarshal(data, &uuids))
	require.Empty(t, uuids)

	// Create two devices, delete only one of them.
	_, err := tc.gw.DeviceCreate("live-device", "cert1")
	require.NoError(t, err)
	_, err = tc.gw.DeviceCreate("gone-device", "cert2")
	require.NoError(t, err)
	tc.u.AllowedScopes = users.ScopeDevicesD
	tc.DELETE("/devices/gone-device", 204)

	// Only the denied device shows up in the denied list.
	tc.u.AllowedScopes = users.ScopeDevicesR
	data = tc.GET("/denied-devices", 200)
	require.NoError(t, json.Unmarshal(data, &uuids))
	require.Len(t, uuids, 1)
	assert.Equal(t, "gone-device", uuids[0])

	// ...and it is absent from the active list (which has only the live one).
	var devices []apiStorage.DeviceListItem
	data = tc.GET("/devices", 200)
	require.NoError(t, json.Unmarshal(data, &devices))
	require.Len(t, devices, 1)
	assert.Equal(t, "live-device", devices[0].Uuid)
}

func TestApiConfigsFactory(t *testing.T) {
	tc := NewTestClient(t)
	const (
		validConfig1  = `{"test":{"Value":"test config1"}}`
		validConfig2  = `{"test2":{"Value":"test config2"}}`
		invalidConfig = `{"test":{"Value1":"test config"}}`
		sotaConfig    = `{"z-50-fioctl.toml":{"Value":"[pacman]"}}`
	)
	reason := "test reason"
	put := func(code int, cfg string) {
		tc.PUT("/configs/factory", code, fmt.Sprintf(`{"Reason":"%s","Files":%s}`, reason, cfg))
	}

	t.Run("Default user scopes", func(t *testing.T) {
		tc.GET("/configs/factory", 403)
		tc.GET("/configs/factory/history", 403)
		put(403, validConfig1)
	})

	tc.u.AllowedScopes = users.ScopeDevicesR
	t.Run("Read-only user scopes", func(t *testing.T) {
		assert.Equal(t, []byte(nil), tc.GET("/configs/factory", 204))
		assert.Equal(t, "[]\n", string(tc.GET("/configs/factory/history", 200)))
		put(403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesRU
		put(403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesR
		put(403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesR | users.ScopeUpdatesRU
		put(403, validConfig1)
	})

	tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesRU
	t.Run("Upload valid config", func(t *testing.T) {
		put(204, validConfig1)
		tc.assertConfigs(tc.GET("/configs/factory", 200), reason, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?show-files=true", 200), reason, validConfig1)
	})

	t.Run("Update valid config", func(t *testing.T) {
		put(204, validConfig2)
		tc.assertConfigs(tc.GET("/configs/factory", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Update invalid config", func(t *testing.T) {
		put(400, invalidConfig)
		tc.assertConfigs(tc.GET("/configs/factory", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Update same config", func(t *testing.T) {
		put(204, validConfig2)
		tc.assertConfigs(tc.GET("/configs/factory", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Update sota override", func(t *testing.T) {
		put(400, sotaConfig)
		tc.assertConfigs(tc.GET("/configs/factory", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("History limit", func(t *testing.T) {
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?limit=0&show-files=true", 200), reason, validConfig2, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?limit=5&show-files=true", 200), reason, validConfig2, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?limit=1&show-files=true", 200), reason, validConfig2)
		tc.GET("/configs/factory/history?limit=11", 400)

		tc.assertConfigsHistory(tc.GET("/configs/factory/history?limit=0", 200), reason, "", "")
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?limit=5", 200), reason, "", "")
		tc.assertConfigsHistory(tc.GET("/configs/factory/history?limit=1", 200), reason, "")
	})

	reason = strings.Repeat("A", 201)
	t.Run("Reason too long", func(t *testing.T) {
		put(400, validConfig1)
	})
}

func TestApiConfigsGroup(t *testing.T) {
	tc := NewTestClient(t)
	const (
		validConfig1  = `{"test":{"Value":"test config1"}}`
		validConfig2  = `{"test2":{"Value":"test config2"}}`
		validConfig3  = `{"test":{"Value":"other config"}}`
		invalidConfig = `{"test":{"Value1":"test config"}}`
		sotaConfig    = `{"z-50-fioctl.toml":{"Value":"[pacman]"}}`
	)
	reason := "test reason"
	put := func(url string, code int, cfg string) {
		tc.PUT(url, code, fmt.Sprintf(`{"Reason":"%s","Files":%s}`, reason, cfg))
	}

	t.Run("Default user scopes", func(t *testing.T) {
		tc.GET("/configs/group/foo", 403)
		tc.GET("/configs/group/foo/history", 403)
		put("/configs/group/foo", 403, validConfig1)
	})

	tc.u.AllowedScopes = users.ScopeDevicesR
	t.Run("Read-only user scopes", func(t *testing.T) {
		tc.GET("/configs/group/foo", 404)
		tc.GET("/configs/group/foo/history", 404)
		put("/configs/group/foo", 403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesRU
		put("/configs/group/foo", 403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesR
		put("/configs/group/foo", 403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesR | users.ScopeUpdatesRU
		put("/configs/group/foo", 403, validConfig1)
	})

	tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesRU
	t.Run("Upload valid config", func(t *testing.T) {
		put("/configs/group/foo", 204, validConfig1)
		put("/configs/group/bar", 204, validConfig3)
		tc.assertConfigs(tc.GET("/configs/group/foo", 200), reason, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?show-files=true", 200), reason, validConfig1)
		tc.assertConfigs(tc.GET("/configs/group/bar", 200), reason, validConfig3)
		tc.assertConfigsHistory(tc.GET("/configs/group/bar/history?show-files=true", 200), reason, validConfig3)
		tc.GET("/configs/group/noo", 404)
		tc.GET("/configs/group/noo/history", 404)
	})

	t.Run("Update valid config", func(t *testing.T) {
		put("/configs/group/foo", 204, validConfig2)
		tc.assertConfigs(tc.GET("/configs/group/foo", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?show-files=true", 200), reason, validConfig2, validConfig1)
		tc.assertConfigs(tc.GET("/configs/group/bar", 200), reason, validConfig3)
		tc.assertConfigsHistory(tc.GET("/configs/group/bar/history?show-files=true", 200), reason, validConfig3)
	})

	t.Run("Update invalid config", func(t *testing.T) {
		put("/configs/group/foo", 400, invalidConfig)
		tc.assertConfigs(tc.GET("/configs/group/foo", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Update same config", func(t *testing.T) {
		put("/configs/group/foo", 204, validConfig2)
		tc.assertConfigs(tc.GET("/configs/group/foo", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Update bad group name", func(t *testing.T) {
		put("/configs/group/foo%20bar", 400, validConfig2)
	})

	t.Run("Update sota override", func(t *testing.T) {
		put("/configs/group/foo", 204, sotaConfig)
		tc.assertConfigs(tc.GET("/configs/group/foo", 200), reason, sotaConfig)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?show-files=true", 200), reason, sotaConfig, validConfig2, validConfig1)
	})

	t.Run("History limit", func(t *testing.T) {
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=0&show-files=true", 200), reason, sotaConfig, validConfig2, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=5&show-files=true", 200), reason, sotaConfig, validConfig2, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=2&show-files=true", 200), reason, sotaConfig, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=1&show-files=true", 200), reason, sotaConfig)
		tc.GET("/configs/group/foo/history?limit=11", 400)

		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=0", 200), reason, "", "", "")
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=5", 200), reason, "", "", "")
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=2", 200), reason, "", "")
		tc.assertConfigsHistory(tc.GET("/configs/group/foo/history?limit=1", 200), reason, "")
	})

	reason = strings.Repeat("A", 201)
	t.Run("Reason too long", func(t *testing.T) {
		put("/configs/group/foo", 400, validConfig1)
	})

	t.Run("Known group names", func(t *testing.T) {
		assert.Equal(t, "[\"bar\",\"foo\"]\n", string(tc.GET("/known-labels/device-groups", 200)))
	})
}

func TestApiConfigsDevice(t *testing.T) {
	tc := NewTestClient(t)
	const (
		validConfig1  = `{"test":{"Value":"test config1"}}`
		validConfig2  = `{"test2":{"Value":"test config2"}}`
		validConfig3  = `{"test":{"Value":"other config"}}`
		invalidConfig = `{"test":{"Value1":"test config"}}`
		sotaConfig    = `{"z-50-fioctl.toml":{"Value":"[pacman]"}}`
	)
	reason := "test reason"
	put := func(url string, code int, cfg string) {
		tc.PUT(url, code, fmt.Sprintf(`{"Reason":"%s","Files":%s}`, reason, cfg))
	}

	_, err := tc.gw.DeviceCreate("foo", "cert1")
	require.NoError(t, err)
	_, err = tc.gw.DeviceCreate("bar", "cert1")
	require.NoError(t, err)

	t.Run("Default user scopes", func(t *testing.T) {
		tc.GET("/configs/device/foo", 403)
		tc.GET("/configs/device/foo/history", 403)
		put("/configs/device/foo", 403, validConfig1)
	})

	tc.u.AllowedScopes = users.ScopeDevicesR
	t.Run("Read-only user scopes", func(t *testing.T) {
		tc.GET("/configs/device/foo", 204)
		tc.GET("/configs/device/foo/history", 200)
		put("/configs/device/foo", 403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesRU
		put("/configs/device/foo", 403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesR
		put("/configs/device/foo", 403, validConfig1)
		tc.u.AllowedScopes = users.ScopeDevicesR | users.ScopeUpdatesRU
		put("/configs/device/foo", 403, validConfig1)
	})

	tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesRU
	t.Run("Upload valid config", func(t *testing.T) {
		put("/configs/device/foo", 204, validConfig1)
		put("/configs/device/bar", 204, validConfig3)
		tc.assertConfigs(tc.GET("/configs/device/foo", 200), reason, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?show-files=true", 200), reason, validConfig1)
		tc.assertConfigs(tc.GET("/configs/device/bar", 200), reason, validConfig3)
		tc.assertConfigsHistory(tc.GET("/configs/device/bar/history?show-files=true", 200), reason, validConfig3)
	})

	t.Run("Update valid config", func(t *testing.T) {
		put("/configs/device/foo", 204, validConfig2)
		tc.assertConfigs(tc.GET("/configs/device/foo", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?show-files=true", 200), reason, validConfig2, validConfig1)
		tc.assertConfigs(tc.GET("/configs/device/bar", 200), reason, validConfig3)
		tc.assertConfigsHistory(tc.GET("/configs/device/bar/history?show-files=true", 200), reason, validConfig3)
	})

	t.Run("Update invalid config", func(t *testing.T) {
		put("/configs/device/foo", 400, invalidConfig)
		tc.assertConfigs(tc.GET("/configs/device/foo", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Update same config", func(t *testing.T) {
		put("/configs/device/foo", 204, validConfig2)
		tc.assertConfigs(tc.GET("/configs/device/foo", 200), reason, validConfig2)
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?show-files=true", 200), reason, validConfig2, validConfig1)
	})

	t.Run("Inexistent device", func(t *testing.T) {
		tc.GET("/configs/device/noo", 404)
		tc.GET("/configs/device/noo/history", 404)
		put("/configs/device/noo", 404, validConfig3)
	})

	t.Run("Update sota override", func(t *testing.T) {
		put("/configs/device/bar", 204, sotaConfig)
		tc.assertConfigs(tc.GET("/configs/device/bar", 200), reason, sotaConfig)
		tc.assertConfigsHistory(tc.GET("/configs/device/bar/history?show-files=true", 200), reason, sotaConfig, validConfig3)
	})

	t.Run("History limit", func(t *testing.T) {
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?limit=0&show-files=true", 200), reason, validConfig2, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?limit=5&show-files=true", 200), reason, validConfig2, validConfig1)
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?limit=1&show-files=true", 200), reason, validConfig2)
		tc.GET("/configs/device/foo/history?limit=11", 400)

		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?limit=0", 200), reason, "", "")
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?limit=5", 200), reason, "", "")
		tc.assertConfigsHistory(tc.GET("/configs/device/foo/history?limit=1", 200), reason, "")
	})

	reason = strings.Repeat("A", 201)
	t.Run("Reason too long", func(t *testing.T) {
		put("/configs/device/foo", 400, validConfig1)
	})
}

func TestApiConfigsDeviceApplied(t *testing.T) {
	tc := NewTestClient(t)

	_, err := tc.gw.DeviceCreate("foo", "cert1")
	require.NoError(t, err)

	tc.u.AllowedScopes = users.ScopeDevicesR

	t.Run("No applied config yet", func(t *testing.T) {
		tc.GET("/configs/device/foo/applied", 204)
	})

	t.Run("Inexistent device", func(t *testing.T) {
		tc.GET("/configs/device/noo/applied", 404)
	})

	t.Run("Default user scopes", func(t *testing.T) {
		tc.u.AllowedScopes = 0
		tc.GET("/configs/device/foo/applied", 403)
		tc.u.AllowedScopes = users.ScopeDevicesR
	})

	// Write an applied config as the gateway would after delivering config to a device.
	device, err := tc.gw.DeviceGet("foo")
	require.NoError(t, err)
	cfg := storage.AppliedConfigs{
		Files:     map[string]storage.ConfigFile{"test": {Value: "hello"}},
		AppliedAt: time.Now().Unix(),
	}
	audit := &cfg.AuditTrail[1]
	audit.CreatedAt = time.Now().Add(-time.Minute).Unix()
	audit.CreatedBy = "bob"
	require.NoError(t, device.SaveAppliedConfigs(cfg))

	t.Run("Returns applied config envelope", func(t *testing.T) {
		body := tc.GET("/configs/device/foo/applied", 200)
		var applied storage.AppliedConfigs
		require.NoError(t, json.Unmarshal(body, &applied))
		assert.Equal(t, cfg.AppliedAt, applied.AppliedAt)
		assert.Equal(t, cfg.Files, applied.Files)
		assert.Equal(t, cfg.AuditTrail, applied.AuditTrail)
	})
}

func TestApiConfigsUpload(t *testing.T) {
	tc := NewTestClient(t)

	// Extensive testing of the upload logic is a part of the storage/api tests.
	// Here we only need to test the Web part: handlers/transport/auth.
	validTarFiles := map[string]string{
		"factory/.journal":     "deadbeef:123456\nelvisalive:137137\n",
		"factory/deadbeef":     `{"test":{"Value":"test factory config"}}`,
		"group/beta/.journal":  "killbill:2003\n",
		"group/beta/killbill":  `{"samurai":{"Value":"test group config"}}`,
		"factory/elvisalive":   `{"test":{"Value":"test factory config latest version"}}`,
		"device/uuid/.journal": "",
	}

	t.Run("Failure on default user scopes", func(t *testing.T) {
		r := tarBuffer(t, validTarFiles)
		tc.PUT("/configs", 403, r, "Content-Type", "application/x-tar")
	})

	tc.u.AllowedScopes = users.ScopeDevicesR | users.ScopeUpdatesRU
	t.Run("Failure on updates read-write and devices read-only", func(t *testing.T) {
		r := tarBuffer(t, validTarFiles)
		tc.PUT("/configs", 403, r, "Content-Type", "application/x-tar")
	})

	tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesR
	t.Run("Failure on devices read-write and updates read-only", func(t *testing.T) {
		r := tarBuffer(t, validTarFiles)
		tc.PUT("/configs", 403, r, "Content-Type", "application/x-tar")
	})

	tc.u.AllowedScopes = users.ScopeDevicesRU | users.ScopeUpdatesRU
	t.Run("Success on devices and updates read-write and tar transport", func(t *testing.T) {
		r := tarBuffer(t, validTarFiles)
		tc.PUT("/configs", 200, r, "Content-Type", "application/x-tar")
	})

	t.Run("Success on devices and updates read-write and tar.gz transport", func(t *testing.T) {
		r := gzipBuffer(t, tarBuffer(t, validTarFiles))
		tc.PUT("/configs", 200, r, "Content-Type", "application/x-tar", "Content-Encoding", "gzip")
	})

	t.Run("Success on devices and updates read-write and gzip transport", func(t *testing.T) {
		r := gzipBuffer(t, tarBuffer(t, validTarFiles))
		tc.PUT("/configs", 200, r, "Content-Type", "application/gzip")
	})
}

func TestApiUpdateCreate(t *testing.T) {
	tc := NewTestClient(t)

	maxTag := "main-" + strings.Repeat("a", 75)
	validTargets := `{"signed": {"targets": {"foo": {"custom": {"tags": ["main", "1", "` + maxTag + `"]}}}}}`

	validTar := tarBuffer(t, map[string]string{
		"tuf/root.json":              `{"signed":{}}`,
		"tuf/targets.json":           validTargets,
		"ostree_repo/config":         "[core]\nrepo_version=1\n",
		"ostree_repo/refs/heads/foo": "abc123",
	})

	// Should require auth scope
	tc.POST("/updates/main/v1.0", 403, bytes.NewReader(validTar.Bytes()),
		"Content-Type", "application/x-tar")

	tc.u.AllowedScopes = users.ScopeUpdatesRU

	// Valid tar with tuf + ostree_repo
	tc.POST("/updates/main/v1.0", 201, bytes.NewReader(validTar.Bytes()),
		"Content-Type", "application/x-tar")

	// Verify files were extracted to the right place
	updatesDir := tc.fs.Config.UpdatesDir()
	root, err := os.ReadFile(filepath.Join(updatesDir, "v1.0", "tuf", "root.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"signed":{}}`, string(root))
	config, err := os.ReadFile(filepath.Join(updatesDir, "v1.0", "ostree_repo", "config"))
	require.NoError(t, err)
	assert.Equal(t, "[core]\nrepo_version=1\n", string(config))

	// Valid tar with tuf + apps (no ostree_repo)
	appsTar := tarBuffer(t, map[string]string{
		"tuf/root.json":    `{"signed":{}}`,
		"tuf/targets.json": validTargets,
		"apps/myapp.json":  `{"name":"myapp"}`,
	})
	tc.POST("/updates/main/v2.0", 201, bytes.NewReader(appsTar.Bytes()),
		"Content-Type", "application/x-tar")
	appData, err := os.ReadFile(filepath.Join(updatesDir, "v2.0", "apps", "myapp.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"myapp"}`, string(appData))

	// Duplicate tag and name
	tc.POST("/updates/main/v2.0", 409, bytes.NewReader(appsTar.Bytes()),
		"Content-Type", "application/x-tar")

	// Valid tar with tuf + ostree_repo + apps (both present)
	bothTar := tarBuffer(t, map[string]string{
		"tuf/root.json":      `{"signed":{}}`,
		"tuf/targets.json":   validTargets,
		"ostree_repo/config": "[core]\n",
		"apps/myapp.json":    `{}`,
	})
	tc.POST("/updates/main/v3.0", 201, bytes.NewReader(bothTar.Bytes()),
		"Content-Type", "application/x-tar")

	// Valid tar with tuf + ostree_repo + apps (both present)
	// BUT - targets.json has invalid tag. An update for "main" isn't going to work if the update
	// doesn't have a target with tagged with "main"
	bothTar = tarBuffer(t, map[string]string{
		"tuf/root.json":      `{"signed":{}}`,
		"tuf/targets.json":   `{"signed": {"targets": {"foo": {"custom": {"tags": ["invalid"]}}}}}`,
		"ostree_repo/config": "[core]\n",
		"apps/myapp.json":    `{}`,
	})
	tc.POST("/updates/main/v3.1", 400, bytes.NewReader(bothTar.Bytes()),
		"Content-Type", "application/x-tar")

	// Missing tuf directory
	noTufTar := tarBuffer(t, map[string]string{
		"ostree_repo/config": "[core]\n",
	})
	data := tc.POST("/updates/main/v-bad1", 400, bytes.NewReader(noTufTar.Bytes()),
		"Content-Type", "application/x-tar")
	assert.Contains(t, string(data), "invalid update archive")

	// Missing ostree_repo and apps
	noContentTar := tarBuffer(t, map[string]string{
		"tuf/root.json": `{"signed":{}}`,
	})
	data = tc.POST("/updates/main/v-bad2", 400, bytes.NewReader(noContentTar.Bytes()),
		"Content-Type", "application/x-tar")
	assert.Contains(t, string(data), "invalid update archive")

	// Gzip-compressed tar via Content-Type
	gzTar := gzipBuffer(t, tarBuffer(t, map[string]string{
		"tuf/root.json":      `{"signed":{}}`,
		"tuf/targets.json":   validTargets,
		"ostree_repo/config": "[core]\n",
	}))
	tc.POST("/updates/main/v4.0", 201, bytes.NewReader(gzTar.Bytes()),
		"Content-Type", "application/gzip")
	_, err = os.ReadFile(filepath.Join(updatesDir, "v4.0", "tuf", "root.json"))
	require.NoError(t, err)

	// Gzip-compressed tar via Content-Encoding header
	gzTar2 := gzipBuffer(t, tarBuffer(t, map[string]string{
		"tuf/root.json":      `{"signed":{}}`,
		"tuf/targets.json":   validTargets,
		"ostree_repo/config": "[core]\n",
	}))
	tc.POST("/updates/main/v5.0", 201, bytes.NewReader(gzTar2.Bytes()),
		"Content-Type", "application/x-tar",
		"Content-Encoding", "gzip")
	_, err = os.ReadFile(filepath.Join(updatesDir, "v5.0", "tuf", "root.json"))
	require.NoError(t, err)

	// Invalid gzip stream
	tc.POST("/updates/main/v-bad3", 500, strings.NewReader("not-gzip-data"),
		"Content-Type", "application/gzip")

	for _, name := range []string{".", "..", ".hidden", "_name", "-name", "main+dev", strings.Repeat("a", 81)} {
		body := tc.POST("/updates/main/"+name, http.StatusNotFound, bytes.NewReader(validTar.Bytes()),
			"Content-Type", "application/x-tar")
		require.Contains(t, string(body), "Update name must match")

		body = tc.POST("/updates/"+name+"/bad-tag", http.StatusNotFound, bytes.NewReader(validTar.Bytes()),
			"Content-Type", "application/x-tar")
		require.Contains(t, string(body), "Tag must match")
	}
	for _, name := range []string{"1", "v1.0-rc_" + strings.Repeat("a", 72)} {
		tc.POST("/updates/main/"+name, http.StatusCreated, bytes.NewReader(validTar.Bytes()),
			"Content-Type", "application/x-tar")
	}

	tc.POST("/updates/1/short-tag", http.StatusCreated, bytes.NewReader(validTar.Bytes()),
		"Content-Type", "application/x-tar")
	tc.POST("/updates/"+maxTag+"/long-tag", http.StatusCreated, bytes.NewReader(validTar.Bytes()),
		"Content-Type", "application/x-tar")

	// Invalid update path params
	tc.POST("/updates/../../etc/v1.0", 404, bytes.NewReader(validTar.Bytes()),
		"Content-Type", "application/x-tar")
}

var tarBuffer = storageTesting.CreateTarBuffer

func gzipBuffer(t *testing.T, data *bytes.Buffer) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	defer func() { require.NoError(t, gw.Close()) }()
	_, err := io.Copy(gw, data)
	require.NoError(t, err)
	return &buf
}
