// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filetarget

import (
	"io"
	"os"
)

// tempFile — открытый временный файл записи состояния.
type tempFile interface {
	Write(p []byte) (int, error)
	Sync() error
	Close() error
	Name() string
}

// fileOps — файловые операции backend'а. Выделены, чтобы тесты могли имитировать короткую запись, «диск заполнен»,
// сбои fsync/rename и fsync каталога.
type fileOps interface {
	MkdirAll(dir string) error
	ReadFile(path string, max int64) ([]byte, error)
	ReadDir(dir string) ([]string, error)
	Stat(path string) (os.FileInfo, error)
	CreateTemp(dir string) (tempFile, error)
	Rename(oldPath, newPath string) error
	Remove(path string) error
	SyncDir(dir string) error
}

type osFS struct{}

func (osFS) MkdirAll(dir string) error { return os.MkdirAll(dir, 0o700) }

// ReadFile читает не больше max байт; больший файл — os.ErrInvalid (вызывающий превращает его в ErrUnavailable).
func (osFS) ReadFile(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, os.ErrInvalid
	}
	return data, nil
}

func (osFS) ReadDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

func (osFS) Stat(path string) (os.FileInfo, error) { return os.Stat(path) }

// CreateTemp создаёт файл с O_EXCL и правами 0600.
func (osFS) CreateTemp(dir string) (tempFile, error) {
	return os.CreateTemp(dir, tempPrefix+"*"+tempSuffix)
}

func (osFS) Rename(oldPath, newPath string) error { return os.Rename(oldPath, newPath) }
func (osFS) Remove(path string) error             { return os.Remove(path) }
func (osFS) SyncDir(dir string) error             { return syncDir(dir) }
