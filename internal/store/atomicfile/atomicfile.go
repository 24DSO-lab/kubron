// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package atomicfile — durable atomic replacement файла и строгое чтение JSON для File-хранилищ.
//
// Запись: временный файл (0600, O_EXCL) → полная запись с проверкой длины → fsync → rename → fsync каталога.
// На диске всегда либо прежний, либо новый файл целиком. Если исход нельзя доказать (сбой fsync каталога после
// rename), Writer «отравляется»: вызывающий обязан отвечать «недоступно» до переоткрытия (fail closed).
// Пакет не потокобезопасен: вызывающий держит свой мьютекс на время чтения-изменения-записи.
package atomicfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	tempPrefix = ".atomic-"
	tempSuffix = ".tmp"
)

// TempFile — открытый временный файл записи.
type TempFile interface {
	Write(p []byte) (int, error)
	Sync() error
	Close() error
	Name() string
}

// FS — файловые операции. Выделены, чтобы тесты могли имитировать короткую запись, «диск заполнен», сбои
// fsync/rename и fsync каталога.
type FS interface {
	MkdirAll(dir string) error
	ReadFile(path string, max int64) ([]byte, error)
	ReadDir(dir string) ([]string, error)
	CreateTemp(dir string) (TempFile, error)
	Rename(oldPath, newPath string) error
	Remove(path string) error
	SyncDir(dir string) error
}

// OS — реализация FS на пакете os.
type OS struct{}

// MkdirAll создаёт каталог с правами 0700.
func (OS) MkdirAll(dir string) error { return os.MkdirAll(dir, 0o700) }

// ReadFile читает не больше max байт; больший файл — os.ErrInvalid.
func (OS) ReadFile(path string, max int64) ([]byte, error) {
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

// ReadDir возвращает имена записей каталога.
func (OS) ReadDir(dir string) ([]string, error) {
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

// CreateTemp создаёт временный файл с O_EXCL и правами 0600.
func (OS) CreateTemp(dir string) (TempFile, error) {
	return os.CreateTemp(dir, tempPrefix+"*"+tempSuffix)
}

// Rename заменяет файл.
func (OS) Rename(oldPath, newPath string) error { return os.Rename(oldPath, newPath) }

// Remove удаляет файл.
func (OS) Remove(path string) error { return os.Remove(path) }

// SyncDir сбрасывает запись каталога на диск.
func (OS) SyncDir(dir string) error { return syncDir(dir) }

// Writer выполняет durable-замену и помнит «отравление».
type Writer struct {
	FS       FS
	poisoned bool
}

// Poisoned сообщает, что исход последней записи нельзя доказать: хранилище обязано отвечать «недоступно».
func (w *Writer) Poisoned() bool { return w.poisoned }

// Replace durable-заменяет path содержимым data. false — запись не состоялась (прежний файл цел) либо исход
// неизвестен (тогда Poisoned() == true).
func (w *Writer) Replace(path string, data []byte) bool {
	dir := filepath.Dir(path)
	f, err := w.FS.CreateTemp(dir)
	if err != nil {
		return false
	}
	tmp := f.Name()
	drop := func() bool {
		_ = f.Close()
		_ = w.FS.Remove(tmp)
		return false
	}
	if n, err := f.Write(data); err != nil || n != len(data) {
		return drop()
	}
	if f.Sync() != nil {
		return drop()
	}
	if f.Close() != nil {
		_ = w.FS.Remove(tmp)
		return false
	}
	if w.FS.Rename(tmp, path) != nil {
		_ = w.FS.Remove(tmp)
		return false
	}
	if w.FS.SyncDir(dir) != nil {
		w.poisoned = true // файл мог замениться, а запись каталога — нет: исход доказать нельзя
		return false
	}
	return true
}

// CleanTemps удаляет недописанные временные файлы прошлых запусков (прежний файл при этом цел).
func CleanTemps(fs FS, dir string) {
	names, err := fs.ReadDir(dir)
	if err != nil {
		return
	}
	for _, n := range names {
		if strings.HasPrefix(n, tempPrefix) && strings.HasSuffix(n, tempSuffix) {
			_ = fs.Remove(filepath.Join(dir, n))
		}
	}
}

// IsTemp сообщает, что имя принадлежит временному файлу пакета (для тестов).
func IsTemp(name string) bool {
	return strings.HasPrefix(name, tempPrefix) && strings.HasSuffix(name, tempSuffix)
}

// DecodeStrict разбирает ровно один JSON-документ без неизвестных полей и без хвоста. Причина отказа наружу не
// нужна: любое повреждение — «недоступно».
func DecodeStrict(data []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	var extra json.RawMessage
	return errors.Is(dec.Decode(&extra), io.EOF)
}
