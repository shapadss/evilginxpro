// Package core - automatic backups of the sessions database and config.
//
// Copies data.db and config.json into ~/.evilginx/backups/ on a timer,
// keeping only the newest BACKUP_KEEP copies.
//
// Configuration (all optional):
//
//	BACKUP_ENABLED=0        disables backups (default: enabled)
//	BACKUP_INTERVAL_HOURS   hours between backups (default 6)
//	BACKUP_KEEP             how many copies to keep (default 10)
package core

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kgretzky/evilginx2/log"
)

// AutoBackup periodically copies the database and config into a backups folder.
type AutoBackup struct {
	sourceDBPath string
	backupDir    string
	keep         int
	interval     int
	stop         chan struct{}
}

// backupEnabled reports whether backups are on. Default: enabled.
func backupEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("BACKUP_ENABLED")))
	if raw == "" {
		return true
	}
	switch raw {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// backupIntervalHours reads BACKUP_INTERVAL_HOURS (default 6).
func backupIntervalHours() int {
	raw := strings.TrimSpace(os.Getenv("BACKUP_INTERVAL_HOURS"))
	if raw == "" {
		return 6
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 {
		return 6
	}
	return v
}

// backupKeepCount reads BACKUP_KEEP (default 10).
func backupKeepCount() int {
	raw := strings.TrimSpace(os.Getenv("BACKUP_KEEP"))
	if raw == "" {
		return 10
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 {
		return 10
	}
	return v
}

// StartAutoBackup launches the backup timer, or returns nil when disabled.
func StartAutoBackup(dbPath string) *AutoBackup {
	if !backupEnabled() {
		log.Debug("backup: disabled (BACKUP_ENABLED=0)")
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		log.Warning("backup: could not resolve home directory: %v", err)
		return nil
	}
	backupDir := filepath.Join(home, ".evilginx", "backups")
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		log.Warning("backup: could not create %s: %v", backupDir, err)
		return nil
	}
	b := &AutoBackup{
		sourceDBPath: dbPath,
		backupDir:    backupDir,
		keep:         backupKeepCount(),
		interval:     backupIntervalHours(),
		stop:         make(chan struct{}),
	}
	go b.loop()
	log.Info("backup: automatic backups enabled - every %d hour(s) into %s", b.interval, backupDir)
	return b
}

// Stop stops the backups. Safe to call on a nil backup.
func (b *AutoBackup) Stop() {
	if b == nil {
		return
	}
	select {
	case <-b.stop:
		// already closed
	default:
		close(b.stop)
	}
}

// loop fires the backup on every tick until stopped.
func (b *AutoBackup) loop() {
	ticker := time.NewTicker(time.Duration(b.interval) * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			b.backupOnce()
		case <-b.stop:
			return
		}
	}
}

// backupOnce copies the database and config, then prunes old copies.
func (b *AutoBackup) backupOnce() {
	if _, err := os.Stat(b.sourceDBPath); err != nil {
		log.Debug("backup: %s does not exist yet, skipping", b.sourceDBPath)
		return
	}
	stamp := time.Now().UTC().Format("20060102_150405")

	dbDst := filepath.Join(b.backupDir, fmt.Sprintf("data_%s.db", stamp))
	if err := backupCopyFile(b.sourceDBPath, dbDst); err != nil {
		log.Error("backup: could not copy database: %v", err)
	} else {
		log.Info("backup: database copied to %s", dbDst)
	}

	cfgPath := filepath.Join(filepath.Dir(b.sourceDBPath), "config.json")
	if _, err := os.Stat(cfgPath); err == nil {
		cfgDst := filepath.Join(b.backupDir, fmt.Sprintf("config_%s.json", stamp))
		if err := backupCopyFile(cfgPath, cfgDst); err != nil {
			log.Error("backup: could not copy config: %v", err)
		} else {
			log.Debug("backup: config copied to %s", cfgDst)
		}
	}

	b.pruneOldBackups()
}

// backupCopyFile copies one file, creating the destination with 0600 perms.
func backupCopyFile(src string, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, 0600)
}

// pruneOldBackups keeps only the newest b.keep backup files (both data_ and
// config_ files count together, so they age out at the same rate).
func (b *AutoBackup) pruneOldBackups() {
	entries, err := os.ReadDir(b.backupDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if (strings.HasPrefix(n, "data_") && strings.HasSuffix(n, ".db")) ||
			(strings.HasPrefix(n, "config_") && strings.HasSuffix(n, ".json")) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for len(names) > b.keep {
		oldest := names[0]
		names = names[1:]
		if rerr := os.Remove(filepath.Join(b.backupDir, oldest)); rerr != nil {
			log.Error("backup: prune %s: %v", oldest, rerr)
		} else {
			log.Debug("backup: pruned old backup %s", oldest)
		}
	}
}
