// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package pgtest предоставляет хелперы для тестов internal/pgstore:
// изолированная PostgreSQL-БД на тест, созданная из шаблона через
// CREATE DATABASE ... TEMPLATE. Это позволяет запускать тесты параллельно
// (t.Parallel) без конфликтов на схему public.
package pgtest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// createTestDBMu сериализует CREATE DATABASE ... TEMPLATE из одного шаблона:
// PostgreSQL не позволяет одновременно создавать несколько баз из одного
// шаблона — вторая и следующая получают 55006. Мутекс не блокирует тесты,
// которые уже имеют свои собственные базы и работают параллельно.
var createTestDBMu sync.Mutex

// NewTestDB создаёт отдельную базу данных для теста из шаблона, указанного
// в templateDSN (обычно KUBRON_TEST_DATABASE_URL, указывающий на БД-шаблон с
// уже применёнными миграциями). Имя базы уникально для каждого вызова, поэтому
// тесты можно запускать параллельно (t.Parallel). Регистрирует t.Cleanup, который
// завершает соединения и удаляет базу после теста. Возвращает DSN тестовой базы.
func NewTestDB(t *testing.T, templateDSN string) string {
	t.Helper()

	cfg, err := pgx.ParseConfig(templateDSN)
	if err != nil {
		t.Fatalf("разбор URL тестовой базы: %v", err)
	}
	templateDB := cfg.Database
	if templateDB == "" {
		t.Fatal("KUBRON_TEST_DATABASE_URL не указывает имя базы данных")
	}

	// Админ-соединение к базе postgres для создания/удаления тестовых баз.
	adminCfg := *cfg
	adminCfg.Database = "postgres"
	adminDSN := adminCfg.ConnString()

	dbName := sanitizeDBName(t.Name())

	admin, err := pgx.Connect(context.Background(), adminDSN)
	if err != nil {
		t.Fatalf("подключение к админской базе postgres: %v", err)
	}
	defer admin.Close(context.Background())

	dropIdent := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+dropIdent); err != nil {
		// База от предыдущего прогона может быть занята активными соединениями
		// других тестов. Имя уже уникально благодаря счётчику, поэтому просто
		// пропускаем удаление — новая база создаётся с уникальным именем.
		t.Logf("удаление старой тестовой базы %q: %v (продолжаем с новым именем)", dbName, err)
	}

	createTestDBMu.Lock()
	defer createTestDBMu.Unlock()

	templateIdent := pgx.Identifier{templateDB}.Sanitize()
	createIdent := pgx.Identifier{dbName}.Sanitize()
	query := fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, createIdent, templateIdent)
	if _, err := admin.Exec(context.Background(), query); err != nil {
		// PostgreSQL 55006 — шаблонная база accessed by other users. Это может
		// происходить при параллельном запуске: другие тесты тоже создают свои
		// базы из того же шаблона. Не рвём чужие соединения — ждём освобождения
		// шаблона и пробуем ещё раз.
		if isPgErrorCode(err, "55006") {
			// Шаблон занят другим тестом. Ждём освобождения и повторяем
			// несколько раз с краткой паузой — другой тест скоро закончит
			// CREATE DATABASE из того же шаблона и закроет соединение.
			var err2 error
			for attempts := 0; attempts < 5; attempts++ {
				time.Sleep(100 * time.Millisecond)
				if _, err2 = admin.Exec(context.Background(), query); err2 == nil {
					break
				}
				if !isPgErrorCode(err2, "55006") {
					break
				}
			}
			if err2 != nil {
				t.Fatalf("создание тестовой базы %q из шаблона %q (после ожидания): %v", dbName, templateDB, err2)
			}
		} else {
			t.Fatalf("создание тестовой базы %q из шаблона %q: %v", dbName, templateDB, err)
		}
	}

	perTestCfg := *cfg
	perTestCfg.Database = dbName
	perTestDSN := perTestCfg.ConnString()

	// t.Setenv здесь НЕ используется: env-переменные — глобальное состояние
	// процесса, а при -parallel несколько тестов одного пакета работают
	// одновременно. Вызов t.Setenv в одном тесте перезаписал бы KUBRON_TEST_DATABASE_URL
	// для всех остальных, и они начали бы использовать чужую изолированную базу
	// вместо шаблона. DSN возвращается из функции и передаётся вызывающим явно.

	t.Cleanup(func() {
		admin2, err := pgx.Connect(context.Background(), adminDSN)
		if err != nil {
			t.Errorf("повторное подключение к postgres для очистки: %v", err)
			return
		}
		defer admin2.Close(context.Background())

		if _, err := admin2.Exec(context.Background(), `DROP DATABASE `+dropIdent); err != nil {
			// База может быть занята соединениями других параллельных тестов.
			// Не рвём их — база будет удалена при следующем прогоне или останется
			// мусором, что не влияет на корректность тестов (имена уникальны).
			t.Logf("удаление тестовой базы %q: %v", dbName, err)
		}
	})

	return perTestDSN
}

// testDBCounter гарантирует уникальность имён тестовых баз у параллельных тестов:
// разные t.Name() после санитации и обрезки могут совпасть, и без счётчика две
// параллельные тестовые функции получили бы одну и ту же базу.
var testDBCounter atomic.Uint64

// isPgErrorCode возвращает true, если err — это pgconn.PgError с заданным
// SQLSTATE кодом (например, "55006" — объект в использовании другими сессиями).
func isPgErrorCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// sanitizeDBName превращает t.Name() в допустимое имя базы PostgreSQL: только
// буквы, цифры и подчёркивание. Имя обрезается так, чтобы в него влезло "_"
// и счётчик, и итоговая длина не превышала лимит PostgreSQL в 63 байта.
// Счётчик делает имя уникальным даже для параллельных тестов с одинаковым
// санитизированным префиксом.
func sanitizeDBName(name string) string {
	var b []byte
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b = append(b, byte(r))
		} else {
			b = append(b, '_')
		}
	}
	if len(b) == 0 {
		b = append(b, 't')
	}
	// Оставляем место под "_" и счётчик (до 10 десятичных цифр).
	const maxBase = 63 - 1 - 10
	if len(b) > maxBase {
		b = b[:maxBase]
	}
	return string(b) + "_" + strconv.FormatUint(testDBCounter.Add(1), 10)
}
