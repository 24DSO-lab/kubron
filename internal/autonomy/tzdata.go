// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"io"
	"strings"
	"sync"
	"time"
)

// PinnedTimeZoneDatabaseID identifies the exact zoneinfo archive embedded from the
// Go 1.27.5 toolchain. Policy evaluation never falls back to host tzdata.
const PinnedTimeZoneDatabaseID = "go1.27.5-embedded-zoneinfo"

//go:embed tzdata/zoneinfo.zip
var pinnedZoneInfo []byte

var (
	zoneInfoOnce  sync.Once
	zoneInfoFiles map[string]*zip.File
	zoneInfoErr   error
)

// LoadTimeZone loads an IANA location from the pinned archive, independent of the
// host operating system's timezone database.
func LoadTimeZone(name string) (*time.Location, error) {
	if name == "" || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return nil, ErrInvalid
	}
	zoneInfoOnce.Do(func() {
		reader, err := zip.NewReader(bytes.NewReader(pinnedZoneInfo), int64(len(pinnedZoneInfo)))
		if err != nil {
			zoneInfoErr = err
			return
		}
		zoneInfoFiles = make(map[string]*zip.File, len(reader.File))
		for _, file := range reader.File {
			zoneInfoFiles[file.Name] = file
		}
	})
	if zoneInfoErr != nil {
		return nil, ErrUnavailable
	}
	file := zoneInfoFiles[name]
	if file == nil {
		return nil, ErrInvalid
	}
	rc, err := file.Open()
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, 1<<20))
	if err != nil {
		return nil, ErrUnavailable
	}
	location, err := time.LoadLocationFromTZData(name, data)
	if err != nil {
		return nil, ErrInvalid
	}
	return location, nil
}
