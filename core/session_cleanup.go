// Package core - session retention cleaner.
//
// Panels like xverginia and kits like BLUE auto-purge old hits so the
// database and dashboard stay fast. This cleaner deletes captured sessions
// older than SESSION_RETENTION_DAYS days (0 or unset = disabled).
package core

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kgretzky/evilginx2/database"
	"github.com/kgretzky/evilginx2/log"
)

// SessionCleaner periodically deletes sessions older than the retention window.
type SessionCleaner struct {
	db            *database.Database
	retentionDays int
	stop          chan struct{}
}

// sessionRetentionDays reads SESSION_RETENTION_DAYS (0 or invalid = disabled).
func sessionRetentionDays() int {
	raw := strings.TrimSpace(os.Getenv("SESSION_RETENTION_DAYS"))
	if raw == "" {
		return 0
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 1 {
		return 0
	}
	return days
}

// StartSessionCleanup launches the cleaner, or returns nil when disabled.
func StartSessionCleanup(db *database.Database) *SessionCleaner {
	days := sessionRetentionDays()
	if db == nil || days < 1 {
		log.Debug("cleanup: session retention disabled (set SESSION_RETENTION_DAYS=N to enable)")
		return nil
	}
	c := &SessionCleaner{
		db:            db,
		retentionDays: days,
		stop:          make(chan struct{}),
	}
	go c.loop()
	log.Info("cleanup: session retention enabled - sessions older than %d day(s) will be deleted", days)
	return c
}

// Stop stops the cleaner. Safe to call on a nil cleaner.
func (c *SessionCleaner) Stop() {
	if c == nil {
		return
	}
	select {
	case <-c.stop:
		// already closed
	default:
		close(c.stop)
	}
}

// loop runs the purge once per hour until stopped.
func (c *SessionCleaner) loop() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.purge()
		case <-c.stop:
			return
		}
	}
}

// purge deletes every session created before the cutoff timestamp.
func (c *SessionCleaner) purge() {
	cutoff := time.Now().AddDate(0, 0, -c.retentionDays).Unix()
	sessions, err := c.db.ListSessions()
	if err != nil {
		log.Error("cleanup: could not list sessions: %v", err)
		return
	}
	deleted := 0
	for _, s := range sessions {
		if s.CreateTime > 0 && s.CreateTime < cutoff {
			if derr := c.db.DeleteSessionById(s.Id); derr == nil {
				deleted++
			} else {
				log.Error("cleanup: could not delete session %d: %v", s.Id, derr)
			}
		}
	}
	if deleted > 0 {
		log.Info("cleanup: deleted %d session(s) older than %d day(s)", deleted, c.retentionDays)
	}
}
