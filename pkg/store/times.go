// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"os"
	"path/filepath"
	"time"

	"github.com/djherbis/times"
	"github.com/docker/go-units"
)

func validBirthTime(ts times.Timespec) (time.Time, bool) {
	if !ts.HasBirthTime() {
		return time.Time{}, false
	}
	b := ts.BirthTime()
	if !b.After(time.Unix(0, 0)) {
		return time.Time{}, false
	}
	return b, true
}

func statCreatedAndModified(dir string, paths ...string) (created, modified *time.Time) {
	var dirModTime *time.Time
	if ts, err := times.Stat(dir); err == nil {
		if b, ok := validBirthTime(ts); ok {
			created = &b
		}
		if m := ts.ModTime(); m.After(time.Unix(0, 0)) {
			dirModTime = &m
		}
	}
	if len(paths) == 0 {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, entry := range entries {
				paths = append(paths, filepath.Join(dir, entry.Name()))
			}
		}
	}
	for _, p := range paths {
		ts, err := times.Stat(p)
		if err != nil {
			continue
		}
		if created == nil {
			if b, ok := validBirthTime(ts); ok {
				created = &b
			}
		}
		if m := ts.ModTime(); m.After(time.Unix(0, 0)) && (modified == nil || m.After(*modified)) {
			modified = &m
		}
	}
	if modified == nil {
		modified = dirModTime
	}
	return created, modified
}

func formatTimeSince(t *time.Time, now time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	d := max(0, now.Sub(*t))
	return units.HumanDuration(d) + " ago"
}

// FormatTimeAgo formats t as a relative duration such as "3 days ago",
// or returns "-" when t is nil or zero.
func FormatTimeAgo(t *time.Time) string {
	return formatTimeSince(t, time.Now())
}
