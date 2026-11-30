// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package storage

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/foundriesio/update-server/clock"
	"github.com/foundriesio/update-server/notifications"
)

// Outer directory structure:
// - $root/factory/ - factory configs
// - $root/group/$name/ - group configs
// - $root/device/$uuid/ - device configs
// Inner directory structure:
// - .journal - an ordered append-only journal of config history, where the last line is the latest config file name.
// - $config_sha256 - each config file contains the entire config JSON, with file name being a sha256 hash of its contents.
// Note: a config file can be technicallt anything; using a sha256 hash as a name simply allows to avoid collisions.
// An interesting aspect is that any config rollbacks will result into the same hash, effectively compressing disk usage.

type ErrConfigUploadBroken struct {
	err         error
	UploadPath  string
	ConfigsPath string
}

func (e ErrConfigUploadBroken) Error() string {
	return e.err.Error()
}

type ConfigsFsHandle struct {
	fs *FsHandle
	osRootHandle
}

func (s ConfigsFsHandle) ReadFactoryConfigHistory(latest int, withFiles bool) (history []*ConfigFileSet, err error) {
	err = s.withHandle(ConfigsFactoryDir, false, func(h configsFsHandle) error {
		history, err = h.readHistory(latest, withFiles)
		return err
	})
	if err != nil {
		err = fmt.Errorf("unexpected error reading factory config history: %w", err)
	}
	return
}

func (s ConfigsFsHandle) WriteFactoryConfig(content, username, reason string) error {
	return s.withHandle(ConfigsFactoryDir, true, func(h configsFsHandle) error {
		if err := h.writeConfig(content, username, reason); err != nil {
			return fmt.Errorf("unexpected error writing factory config: %w", err)
		}
		s.notify("config.updated", "factory", "", username, reason)
		return nil
	})
}

func (s ConfigsFsHandle) PurgeFactoryConfigHistory(keepLatest int) error {
	return s.withHandle(ConfigsFactoryDir, true, func(h configsFsHandle) error {
		if err := h.purgeHistory(keepLatest); err != nil {
			return fmt.Errorf("unexpected error purging factory config history: %w", err)
		}
		return nil
	})
}

func (s ConfigsFsHandle) ReadGroupNames() ([]string, error) {
	if entries, err := fs.ReadDir(s.root.FS(), ConfigsGroupDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	} else {
		// There should be only dir names, but make a sanity check just in case.
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		return names, nil
	}
}

func (s ConfigsFsHandle) ReadGroupConfigHistory(name string, latest int, withFiles bool) (history []*ConfigFileSet, err error) {
	err = s.withHandle(filepath.Join(ConfigsGroupDir, name), false, func(h configsFsHandle) error {
		history, err = h.readHistory(latest, withFiles)
		return err
	})
	if err != nil {
		err = fmt.Errorf("unexpected error reading group config history for %s: %w", name, err)
	}
	return
}

func (s ConfigsFsHandle) WriteGroupConfig(name, content, username, reason string) error {
	return s.withHandle(filepath.Join(ConfigsGroupDir, name), true, func(h configsFsHandle) error {
		if err := h.writeConfig(content, username, reason); err != nil {
			return fmt.Errorf("unexpected error writing group config for %s: %w", name, err)
		}
		s.notify("config.updated", "group", name, username, reason)
		return nil
	})
}

func (s ConfigsFsHandle) PurgeGroupConfigHistory(name string, keepLatest int) error {
	return s.withHandle(filepath.Join(ConfigsGroupDir, name), true, func(h configsFsHandle) error {
		if err := h.purgeHistory(keepLatest); err != nil {
			return fmt.Errorf("unexpected error purging group config history for %s: %w", name, err)
		}
		return nil
	})
}

func (s ConfigsFsHandle) ReadDeviceConfigHistory(uuid string, latest int, withFiles bool) (history []*ConfigFileSet, err error) {
	err = s.withHandle(filepath.Join(ConfigsDeviceDir, uuid), false, func(h configsFsHandle) error {
		history, err = h.readHistory(latest, withFiles)
		return err
	})
	if err != nil {
		err = fmt.Errorf("unexpected error reading device config history for %s: %w", uuid, err)
	}
	return
}

func (s ConfigsFsHandle) WriteDeviceConfig(uuid, content, username, reason string) error {
	return s.withHandle(filepath.Join(ConfigsDeviceDir, uuid), true, func(h configsFsHandle) error {
		if err := h.writeConfig(content, username, reason); err != nil {
			return fmt.Errorf("unexpected error writing device config for %s: %w", uuid, err)
		}
		s.notify("config.updated", "device", uuid, username, reason)
		return nil
	})
}

func (s *ConfigsFsHandle) SaveUpload(payload io.Reader, onCleanupFailure func(error)) error {
	txDir := ".configs-upload-" + rand.Text()[:10]
	root, destDir := filepath.Split(s.root.Name())
	tarRoot, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("unable to open upload storage: %w", err)
	}
	h := tarFsHandle{osRootHandle{root: tarRoot}}
	defer h.Close()
	err = h.unpackTar(payload, destDir,
		TarUnpackReplaceDest(true),
		TarUnpackUseTmpFile("configs.tar"),
		TarUnpackUseTmpDir(txDir),
		TarUnpackOnEvents(tarUnpackEvents{
			onTmpCleanupError: onCleanupFailure,
			onTmpRenameError: func(err error) (bool, error) {
				return true, ErrConfigUploadBroken{
					err:         fmt.Errorf("failed to make uploaded config active: %w", err),
					ConfigsPath: s.root.Name(), // not h.root
					UploadPath:  filepath.Join(h.root.Name(), txDir),
				}
			},
		}),
	)
	// As os.Root follows directory moves, thus `s.root` now points to a backup.
	// Set `s.root` to a newly created directory under the same name.
	newRoot, openErr := os.OpenRoot(s.root.Name())
	if openErr != nil {
		return errors.Join(err, fmt.Errorf("unable to reopen config storage: %w", openErr))
	}
	s.Close()
	s.root = newRoot
	if err == nil {
		s.notify("config.replaced", "all", "", "", "")
	}
	return err
}

func (s ConfigsFsHandle) PurgeDeviceConfigHistory(uuid string, keepLatest int) error {
	return s.withHandle(filepath.Join(ConfigsDeviceDir, uuid), true, func(h configsFsHandle) error {
		if err := h.purgeHistory(keepLatest); err != nil {
			return fmt.Errorf("unexpected error purging device config history for %s: %w", uuid, err)
		}
		return nil
	})
}

func (s ConfigsFsHandle) withHandle(dir string, forUpdate bool, fn func(configsFsHandle) error) error {
	if forUpdate {
		if err := s.root.MkdirAll(dir, defaultDirAccess); err != nil {
			return fmt.Errorf("unable to create file storage for config %s: %w", dir, err)
		}
	}
	root, err := s.root.OpenRoot(dir)
	if !forUpdate && errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	h := configsFsHandle{osRootHandle{root: root}}
	defer h.Close()
	return fn(h)
}

type configsFsHandle struct {
	osRootHandle
}

type configJournalItem struct {
	name      string
	timestamp int64
	username  string
	reason    string
}

func (s configsFsHandle) writeConfig(content, username, reason string) error {
	// A file based 2-phase commit: write to file and then to journal.
	// If either write fails - config write operation is considered as failed.
	// Any orphan config files will be eventually cleaned by purgeHistory.
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	if err := s.writeFile(name, content, defaultFileAccess); err != nil {
		return fmt.Errorf("failed to save config file %s: %w", name, err)
	}
	line := fmt.Sprintf("%s:%x:%s:%s\n", name, clock.Now().Unix(), username, reason)
	if err := s.appendFile(ConfigsJournalFile, line, defaultFileAccess); err != nil {
		_ = s.deleteFile(name, true) // Silence cleanup errors - nothing we can do here.
		return fmt.Errorf("failed to write journal for config file %s: %w", name, err)
	}
	return nil
}

func (s configsFsHandle) readHistory(latest int, withFiles bool) ([]*ConfigFileSet, error) {
	journal, err := s.readJournal()
	if err != nil {
		return nil, err
	}
	if len(journal) == 0 {
		return nil, nil
	}
	if len(journal) > latest {
		journal = journal[len(journal)-latest:]
	}
	// Return the latest config as the first item.
	slices.Reverse(journal)
	configs := make([]*ConfigFileSet, len(journal))
	for idx, info := range journal {
		if configs[idx], err = s.readConfigFiles(info, !withFiles); err != nil {
			return nil, err
		}
	}
	return configs, nil
}

func (s configsFsHandle) purgeHistory(keepLatest int) (err error) {
	// Only files on disk are purged, not the journal file.
	// That's fine, as the journal file size is minimal.
	// This allows preserving a kind of atomicity of the append-only journal file.
	var keepNames, haveNames []string
	if haveNames, err = s.matchFiles("", false); err != nil {
		return fmt.Errorf("failed to read file list from file system: %w", err)
	}
	if len(haveNames) <= keepLatest {
		return
	}
	if keepNames, err = s.readJournalNames(); err != nil {
		return
	}
	if len(keepNames) > keepLatest {
		keepNames = keepNames[len(keepNames)-keepLatest:]
	}
	for _, name := range haveNames {
		if name != ConfigsJournalFile && !slices.Contains(keepNames, name) {
			if err = s.deleteFile(name, true); err != nil {
				break
			}
		}
	}
	return
}

func (s configsFsHandle) readConfigFiles(info configJournalItem, onlyHeader bool) (cfg *ConfigFileSet, err error) {
	cfg = &ConfigFileSet{
		Reason:    info.reason,
		CreatedAt: info.timestamp,
		CreatedBy: info.username,
	}
	if !onlyHeader {
		if cfg.RawFiles, err = s.readFile(info.name, false); err != nil {
			err = fmt.Errorf("failed to read config file %s: %w", info.name, err)
			cfg = nil
		}
	}
	return
}

func (s configsFsHandle) readJournal() ([]configJournalItem, error) {
	var items []configJournalItem
	for line, err := range s.readFileLines(ConfigsJournalFile, true, nil) {
		if err != nil {
			return nil, fmt.Errorf("failed to read journal file: %w", err)
		}
		parts := strings.SplitN(line, ":", 4)
		if len(parts) < 2 {
			return nil, fmt.Errorf("failed to parse journal item %s: wrong format", line)
		}
		ts, err := strconv.ParseInt(parts[1], 16, 64)
		if err != nil {
			return nil, fmt.Errorf("failed to parse journal item %s: wrong format", line)
		}
		var username, reason string
		if len(parts) > 3 { // backward compatible with 2-element history
			username = parts[2]
			reason = parts[3]
		}
		items = append(items, configJournalItem{parts[0], ts, username, reason})
	}
	return items, nil
}

func (s configsFsHandle) readJournalNames() ([]string, error) {
	if items, err := s.readJournal(); err != nil {
		return nil, err
	} else {
		names := make([]string, len(items))
		for idx, item := range items {
			names[idx] = item.name
		}
		return names, nil
	}
}

func (s ConfigsFsHandle) notify(kind, scope, id, username, reason string) {
	if s.fs == nil {
		return
	}
	subject := notifications.Subject{Kind: "config"}
	if scope == "device" {
		subject.UUID = id
	} else {
		subject.Name = id
	}
	s.fs.Notify(kind, subject, map[string]string{"scope": scope, "created_by": username, "reason": reason})
}
