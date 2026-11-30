// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package gateway

import (
	"crypto/x509"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/foundriesio/update-server/notifications"
	"github.com/foundriesio/update-server/storage"
	"github.com/stretchr/testify/require"
)

type eventRecorder struct{ events []notifications.Event }

func (r *eventRecorder) Publish(e notifications.Event) {
	b, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}
	var snapshot notifications.Event
	if err = json.Unmarshal(b, &snapshot); err != nil {
		panic(err)
	}
	r.events = append(r.events, snapshot)
}

func TestDeviceNotifications(t *testing.T) {
	root := t.TempDir()
	db, err := storage.NewDb(filepath.Join(root, "db.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	fs, err := storage.NewFs(root)
	require.NoError(t, err)
	rec := &eventRecorder{}
	fs.Notifications = rec
	s, err := NewStorage(db, fs)
	require.NoError(t, err)
	d, err := s.DeviceCreate("device", "cert")
	require.NoError(t, err)
	require.Equal(t, "device.registered", rec.events[0].Type)
	_, err = s.DeviceCreate("device", "cert")
	require.Error(t, err)
	require.Len(t, rec.events, 1)
	require.NoError(t, d.CheckIn("target", "tag", "hash", "app"))
	require.NoError(t, d.CheckIn("target", "tag", "hash", "app"))
	require.Len(t, rec.events, 2)
	require.Equal(t, "device.checkin", rec.events[1].Type)
	require.Equal(t, "target", rec.events[1].Data.(map[string]any)["target_name"])
	events := UpdateEvents{}.generate("report", 2)
	require.NoError(t, d.ProcessEvents(events))
	require.Equal(t, "device.ota_event", rec.events[2].Type)
	require.Equal(t, "device.ota_event", rec.events[3].Type)
	require.NoError(t, d.SaveAppsStates(`{"deviceTime":"now","ostree":"hash","apps":{}}`))
	require.Equal(t, "device.apps_state", rec.events[4].Type)
	require.NoError(t, d.SaveAppliedConfigs(storage.AppliedConfigs{AppliedAt: 123, Files: map[string]storage.ConfigFile{"secret": {Value: "password"}}}))
	require.Equal(t, "device.config_served", rec.events[5].Type)
	encoded, err := json.Marshal(rec.events[5])
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "password")
	require.NotContains(t, string(encoded), "secret")
	require.NoError(t, d.RotateCert(&x509.Certificate{Raw: []byte("old"), NotAfter: time.Now().Add(time.Hour)}, &x509.Certificate{Raw: []byte("new")}))
	require.Equal(t, "device.certificate_rotated", rec.events[6].Type)
	require.Len(t, rec.events[6].Data.(map[string]any)["new_fingerprint"], 64)
	for _, event := range rec.events {
		require.Equal(t, "device", event.Subject.UUID)
		require.NotEmpty(t, event.ID)
	}
	before := len(rec.events)
	require.NoError(t, db.Close())
	require.Error(t, d.CheckIn("failed", "tag", "hash", "app"))
	require.Equal(t, "target", d.TargetName)
	require.Len(t, rec.events, before)
}

func TestPersistedEventBeforeRolloutLogFailure(t *testing.T) {
	root := t.TempDir()
	db, err := storage.NewDb(filepath.Join(root, "db.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	fs, err := storage.NewFs(root)
	require.NoError(t, err)
	rec := &eventRecorder{}
	fs.Notifications = rec
	s, err := NewStorage(db, fs)
	require.NoError(t, err)
	d, err := s.DeviceCreate("device", "cert")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "updates", "absent"), []byte("block directory"), 0600))
	d.UpdateName = "absent"
	d.Tag = "tag"
	require.Error(t, d.ProcessEvents(UpdateEvents{}.generate("report", 1)))
	require.Len(t, rec.events, 2)
	require.Equal(t, "device.ota_event", rec.events[1].Type)
	require.NoError(t, os.RemoveAll(filepath.Join(root, "devices", "device")))
	require.NoError(t, os.WriteFile(filepath.Join(root, "devices", "device"), []byte("block directory"), 0600))
	require.Error(t, d.SaveAppsStates(`{}`))
	require.Error(t, d.SaveAppliedConfigs(storage.AppliedConfigs{}))
	require.Error(t, d.ProcessEvents(UpdateEvents{}.generate("report", 1)))
	require.Len(t, rec.events, 2)
}
