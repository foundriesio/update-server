// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package gateway

import (
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"time"

	"github.com/foundriesio/update-server/notifications"
	"github.com/foundriesio/update-server/storage"
	"github.com/labstack/gommon/log"
)

var ErrCertPreviouslyUsed = errors.New("certificate was previously used")

type (
	// Convenience aliases for importing modules
	DbHandle = storage.DbHandle
	FsHandle = storage.FsHandle

	AppliedConfigs    = storage.AppliedConfigs
	AppsStates        = storage.AppsStates
	ConfigFile        = storage.ConfigFile
	DeviceUpdateEvent = storage.DeviceUpdateEvent
)

var (
	NewDb = storage.NewDb
	NewFs = storage.NewFs

	TestIdRegex             = storage.TestIdRegex
	ValidCorrelationId      = storage.ValidCorrelationId
	ValidConfigsReasonRegex = storage.ValidConfigsReasonRegex
)

const (
	// TLS certs
	CertsCasPemFile = storage.CertsCasPemFile
	CertsTlsKeyFile = storage.CertsTlsKeyFile
	CertsTlsPemFile = storage.CertsTlsPemFile

	// Per device files/dirs
	ConfigAppliedFile = storage.ConfigAppliedFile
	AktomlFile        = storage.AktomlFile
	HwInfoFile        = storage.HwInfoFile
	NetInfoFile       = storage.NetInfoFile

	EventsPrefix = storage.EventsPrefix
	StatesPrefix = storage.StatesPrefix

	// Per update files/dirs
	TufRootFile      = storage.TufRootFile
	TufTimestampFile = storage.TufTimestampFile
	TufSnapshotFile  = storage.TufSnapshotFile
	TufTargetsFile   = storage.TufTargetsFile

	// Per config class files/dirs
	ConfigSotaOverride = storage.ConfigSotaOverride
	ConfigHistoryLimit = storage.ConfigHistoryLimit
)

type Storage struct {
	db *DbHandle
	fs *FsHandle

	stmtDeviceCheckIn    stmtDeviceCheckIn
	stmtDeviceCreate     stmtDeviceCreate
	stmtDeviceGet        stmtDeviceGet
	stmtDeviceRotateCert stmtDeviceRotateCert

	maxEvents int
	maxStates int
}

type Device struct {
	storage Storage

	Uuid       string `json:"uuid"`
	Apps       string `json:"docker_apps"`
	Deleted    bool   `json:"-"`
	GroupName  string `json:"group_name"`
	LastSeen   int64  `json:"last_seen"`
	OstreeHash string `json:"ostree_hash"`
	Cert       string `json:"cert"`
	TargetName string `json:"target_name"`
	Tag        string `json:"tag"`
	UpdateName string `json:"update_name"`

	groupNameModifiedAt int64
}

func (d *Device) CheckIn(targetName, tag, ostreeHash string, apps string) error {
	now := time.Now().Unix()
	if apps == d.Apps && ostreeHash == d.OstreeHash && tag == d.Tag && targetName == d.TargetName && now-d.LastSeen < 60 {
		// Skip database updating when all fields are the same and last checkin was less than a minute ago.
		return nil
	}
	if err := d.storage.stmtDeviceCheckIn.run(d.Uuid, targetName, tag, ostreeHash, apps, now); err != nil {
		return err
	}
	d.Apps = apps
	d.LastSeen = now
	d.OstreeHash = ostreeHash
	d.Tag = tag
	d.TargetName = targetName
	d.notify("device.checkin", map[string]any{"last_seen": now, "target_name": targetName, "tag": tag, "ostree_hash": ostreeHash, "docker_apps": apps})
	return nil
}

func (d *Device) RotateCert(current, next *x509.Certificate) error {
	nextPEM := certPEM(next)
	expires := current.NotAfter.Unix()
	now := time.Now().Unix()
	if expires < now {
		expires = now
	}

	currentHash := OldCertHash(current.Raw)
	nextHash := OldCertHash(next.Raw)

	err1 := d.storage.stmtDeviceRotateCert.run(d.Uuid, nextPEM, currentHash, nextHash, expires)

	if err1 == nil {
		d.Cert = nextPEM
		d.notify("device.certificate_rotated", map[string]string{"old_fingerprint": fmt.Sprintf("%x", sha256.Sum256(current.Raw)), "new_fingerprint": fmt.Sprintf("%x", sha256.Sum256(next.Raw))})
	}

	success := err1 == nil
	corrId := fmt.Sprintf("certs-%d", time.Now().Unix())
	event := storage.DeviceUpdateEvent{
		Id:         corrId,
		DeviceTime: time.Now().UTC().Format(time.RFC3339),
		Event: storage.DeviceEvent{
			CorrelationId: corrId,
			TargetName:    d.TargetName,
			Success:       &success,
		},
		EventType: storage.DeviceEventType{Id: "CertRotationCompleted", Version: 1},
	}
	if err := d.ProcessEvents([]storage.DeviceUpdateEvent{event}); err != nil {
		slog.Error("Failed to record cert rotation event", "uuid", d.Uuid, "error", err)
	}

	return err1
}

func certPEM(cert *x509.Certificate) string {
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: cert.Raw,
	}))
}

func (d *Device) PutFile(name string, content string) error {
	return d.storage.fs.Devices.WriteFile(d.Uuid, name, content)
}

func (d Device) ProcessEvents(events []storage.DeviceUpdateEvent) error {
	var corrId string
	for _, evt := range events {
		if corrId != "" && corrId != evt.Event.CorrelationId {
			// Events ordering depends onto ModTime.
			// Make sure that a later events file gets a later ModTime.
			// Tests show that filesystem's time precision is good enough for 4 milliseconds delay.
			time.Sleep(4 * time.Millisecond)
		}
		corrId = evt.Event.CorrelationId
		name := fmt.Sprintf("%s-%s", storage.EventsPrefix, corrId)
		bytes, err := json.Marshal(evt)
		if err != nil {
			return err
		}
		if err := d.storage.fs.Devices.AppendFile(d.Uuid, name, string(bytes)+"\n"); err != nil {
			return err
		}
		d.notify("device.ota_event", evt)
		if status := evt.ParseStatus(); len(d.UpdateName) > 0 && len(d.Tag) > 0 {
			status.Uuid = d.Uuid
			bytes, err = json.Marshal(status)
			if err != nil {
				return err
			}
			if err = d.storage.fs.Updates.Logs.AppendFile(
				d.UpdateName, storage.LogRolloutsFile, string(bytes)+"\n"); err != nil {
				return err
			}
		}
	}
	return d.storage.fs.Devices.RolloverFiles(d.Uuid, storage.EventsPrefix, d.storage.maxEvents)
}

func (d Device) SaveAppsStates(content string) error {
	// Apps states ordering depends onto ModTime.
	// Make sure that a later events file gets a later ModTime.
	time.Sleep(4 * time.Millisecond)
	name := fmt.Sprintf("%s-%d", storage.StatesPrefix, time.Now().UnixMilli())
	if err := d.storage.fs.Devices.WriteFile(d.Uuid, name, content); err != nil {
		return err
	}
	d.notify("device.apps_state", json.RawMessage(content))
	return d.storage.fs.Devices.RolloverFiles(d.Uuid, storage.StatesPrefix, d.storage.maxStates)
}

func (d Device) GetAppsFilePath(file string) string {
	return d.storage.fs.Updates.Apps.FilePath(d.UpdateName, file)
}

func (d Device) SaveAppliedConfigs(cfg AppliedConfigs) error {
	bytes, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := d.storage.fs.Devices.WriteFile(d.Uuid, storage.ConfigAppliedFile, string(bytes)); err != nil {
		return err
	}
	d.notify("device.config_served", map[string]any{"applied_at": cfg.AppliedAt, "audit_trail": cfg.AuditTrail})
	return nil
}

func (d Device) GetOstreeFilePath(file string) string {
	return d.storage.fs.Updates.Ostree.FilePath(d.UpdateName, file)
}

func (d Device) GetTufMeta(file string) (string, error) {
	if len(d.UpdateName) == 0 {
		return d.storage.fs.Tuf.ReadDefaultMeta(file)
	}
	return d.storage.fs.Updates.Tuf.ReadFile(d.UpdateName, file)
}

func (d Device) GetConfigs() (configs [3]*storage.ConfigFileSet, timestamp int64, err error) {
	// Returns 3 configs (in order): factory, group, device; and their latest modification timestamp.
	var history []*storage.ConfigFileSet
	timestamp = d.groupNameModifiedAt
	loadConfig := func(history []*storage.ConfigFileSet) *storage.ConfigFileSet {
		if len(history) == 0 {
			return nil
		}
		cfg := history[0]
		if cfg.CreatedAt > timestamp {
			timestamp = cfg.CreatedAt
		}
		return cfg
	}

	if history, err = d.storage.fs.Configs.ReadFactoryConfigHistory(1, true); err != nil {
		return
	} else {
		configs[0] = loadConfig(history)
	}
	if len(d.GroupName) > 0 {
		if history, err = d.storage.fs.Configs.ReadGroupConfigHistory(d.GroupName, 1, true); err != nil {
			return
		} else {
			configs[1] = loadConfig(history)
		}
	}
	if history, err = d.storage.fs.Configs.ReadDeviceConfigHistory(d.Uuid, 1, true); err != nil {
		return
	} else {
		configs[2] = loadConfig(history)
	}
	return
}

func (d Device) GetDeviceConfig() (map[string]ConfigFile, error) {
	history, err := d.storage.fs.Configs.ReadDeviceConfigHistory(d.Uuid, 1, true)
	if err != nil {
		return nil, err
	}
	if len(history) == 0 {
		return map[string]ConfigFile{}, nil
	}

	var files map[string]ConfigFile
	return files, json.Unmarshal([]byte(history[0].RawFiles), &files)
}

func (d Device) SaveDeviceConfig(reason string, rawFiles string) error {
	if err := d.storage.fs.Configs.WriteDeviceConfig(d.Uuid, rawFiles, "device", reason); err != nil {
		return err
	} else if err = d.storage.fs.Configs.PurgeDeviceConfigHistory(d.Uuid, ConfigHistoryLimit); err != nil {
		slog.Error("Failed to clean device config history", "uuid", d.Uuid, "error", err)
	}
	return nil
}

func NewStorage(db *storage.DbHandle, fs *storage.FsHandle) (*Storage, error) {
	handle := Storage{
		db:        db,
		fs:        fs,
		maxEvents: 20,
		maxStates: 10,
	}

	if err := db.InitStmt(
		&handle.stmtDeviceCheckIn,
		&handle.stmtDeviceCreate,
		&handle.stmtDeviceGet,
		&handle.stmtDeviceRotateCert,
	); err != nil {
		return nil, err
	}

	return &handle, nil
}

func (s Storage) DeviceCreate(uuid, cert string) (*Device, error) {
	if !storage.ValidDeviceUUID(uuid) {
		return nil, fmt.Errorf("invalid device UUID: %q", uuid)
	}
	now := time.Now().Unix()
	if err := s.stmtDeviceCreate.run(uuid, cert, now, now); err != nil {
		return nil, err
	}

	d := Device{
		storage:  s,
		Uuid:     uuid,
		Deleted:  false,
		LastSeen: now,
		Cert:     cert,
	}
	d.notify("device.registered", map[string]any{"source": "gateway"})
	return &d, nil
}

func (s Storage) DeviceGet(uuid string) (*Device, error) {
	d := Device{storage: s, Uuid: uuid}
	if err := s.stmtDeviceGet.run(uuid, &d); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return nil, err
	}
	return &d, nil
}

type stmtDeviceCheckIn storage.DbStmt

func (s *stmtDeviceCheckIn) Init(db storage.DbHandle) (err error) {
	s.Stmt, err = db.Prepare("DeviceCheckIn", `
		UPDATE devices
		SET target_name=?, tag=?, ostree_hash=?, apps=?, last_seen=?
		WHERE uuid = ?`,
	)
	return
}

func (s *stmtDeviceCheckIn) run(uuid, targetName, tag, ostreeHash, apps string, lastSeen int64) error {
	_, err := s.Stmt.Exec(targetName, tag, ostreeHash, apps, lastSeen, uuid)
	return err
}

type stmtDeviceCreate storage.DbStmt

func (s *stmtDeviceCreate) Init(db storage.DbHandle) (err error) {
	s.Stmt, err = db.Prepare("DeviceCreate", `
		INSERT INTO devices(uuid, cert, created_at, last_seen, deleted)
		VALUES (?, ?, ?, ?, false)`,
	)
	return
}

func (s *stmtDeviceCreate) run(uuid, cert string, createdAt, lastSeen int64) error {
	_, err := s.Stmt.Exec(uuid, cert, createdAt, lastSeen)
	return err
}

type stmtDeviceGet storage.DbStmt

func (s *stmtDeviceGet) Init(db storage.DbHandle) (err error) {
	s.Stmt, err = db.Prepare("DeviceGet", `
		SELECT
			deleted, cert, group_name, update_name, last_seen, tag, target_name,
			ostree_hash, apps, group_name_modified_at
		FROM devices
		WHERE uuid = ?`,
	)
	return
}

func (s *stmtDeviceGet) run(uuid string, d *Device) error {
	return s.Stmt.QueryRow(uuid).Scan(
		&d.Deleted, &d.Cert, &d.GroupName, &d.UpdateName, &d.LastSeen, &d.Tag, &d.TargetName,
		&d.OstreeHash, &d.Apps, &d.groupNameModifiedAt)
}

type stmtDeviceRotateCert struct {
	db storage.DbHandle
}

func (s *stmtDeviceRotateCert) Init(db storage.DbHandle) (err error) {
	s.db = db
	return nil
}

func (s *stmtDeviceRotateCert) run(uuid, nextCert string, currentHash, nextHash []byte, expires int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err := tx.Rollback(); err != nil {
			log.Error("unable to rollback cert rotation", "error", err)
		}
	}()

	_, err = tx.Exec(`
			INSERT INTO old_certs(expires, hash)
			SELECT :expires, CASE
				WHEN NOT EXISTS (SELECT 1 FROM old_certs WHERE hash = :new_hash)
				THEN :old_hash ELSE :new_hash
			END
		`,
		sql.Named("old_hash", currentHash),
		sql.Named("new_hash", nextHash),
		sql.Named("expires", expires),
	)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
			UPDATE devices 
			SET cert = ? WHERE uuid = ?
		`,
		nextCert,
		uuid,
	)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func OldCertHash(data []byte) []byte {
	h := fnv.New128a()
	_, _ = h.Write(data)
	return h.Sum(nil)
}

func (d Device) notify(kind string, data any) {
	d.storage.fs.Notify(kind, notifications.Subject{Kind: "device", UUID: d.Uuid}, data)
}
