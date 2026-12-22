// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package pgtest даёт каждому тесту собственную базу PostgreSQL, поэтому тесты с БД можно
// запускать параллельно. База клонируется из шаблона (CREATE DATABASE ... TEMPLATE), а шаблон
// собирается штатным мигратором один раз на набор миграций.
//
// Только для тестов: из рабочего кода пакет не импортируется.
package pgtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // драйвер "pgx" для database/sql

	"github.com/24DSO-lab/kubron/internal/migrate"
)

const (
	// setupTimeout ограничивает подготовку базы: зависание должно давать понятную ошибку теста,
	// а не общий таймаут go test.
	setupTimeout = 2 * time.Minute

	// templateLock — ключ advisory-блокировки: go test запускает пакеты отдельными процессами,
	// и шаблон должен собирать только один из них.
	templateLock int64 = 0x6B756274
)

// NewDB создаёт базу теста с применёнными миграциями и возвращает её URL. База удаляется
// после теста. baseURL (обычно KUBRON_TEST_DATABASE_URL) задаёт сервер и учётную запись:
// пользователю нужно право CREATEDB. Саму эту базу тесты не изменяют.
func NewDB(t testing.TB, baseURL string, migrations []migrate.Migration) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()

	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatalf("pgtest: connect: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()

	template, err := ensureTemplate(ctx, admin, baseURL, migrations)
	if err != nil {
		t.Fatalf("pgtest: template database: %v", err)
	}
	name := "kubron_test_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quote(name)+" TEMPLATE "+quote(template)); err != nil {
		t.Fatalf("pgtest: create database: %v", err)
	}
	// Cleanup выполняется в порядке LIFO: пулы, открытые тестом позже, закроются раньше.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
		defer cancel()
		conn, err := pgx.Connect(ctx, baseURL)
		if err != nil {
			t.Errorf("pgtest: connect for cleanup: %v", err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		// База принадлежит только этому тесту, поэтому оставшиеся соединения можно разорвать.
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+quote(name)+" WITH (FORCE)"); err != nil {
			t.Errorf("pgtest: drop database %s: %v", name, err)
		}
	})

	dsn, err := withDatabase(baseURL, name)
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	return dsn
}

// ensureTemplate возвращает имя готового шаблона и при необходимости собирает его. Имя зависит
// от контрольных сумм миграций: после их изменения появляется новый шаблон. Сборка идёт во
// временной базе с переименованием в конце, так что прерванный прогон не оставит
// полуготовый шаблон.
func ensureTemplate(ctx context.Context, admin *pgx.Conn, baseURL string, migrations []migrate.Migration) (string, error) {
	var key []byte
	for _, m := range migrations {
		key = fmt.Appendf(key, "%d:%s\n", m.Version, m.Checksum)
	}
	sum := sha256.Sum256(key)
	name := "kubron_tmpl_" + hex.EncodeToString(sum[:8])

	if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock($1)", templateLock); err != nil {
		return "", err
	}
	defer func() { _, _ = admin.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", templateLock) }()

	var exists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}

	build := name + "_build"
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+quote(build)+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quote(build)); err != nil {
		return "", err
	}
	dsn, err := withDatabase(baseURL, build)
	if err != nil {
		return "", err
	}
	if err := apply(ctx, dsn, migrations); err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+quote(build)+" RENAME TO "+quote(name)); err != nil {
		return "", err
	}
	return name, nil
}

// apply накатывает миграции и закрывает все соединения: шаблон с открытыми сессиями
// клонировать нельзя.
func apply(ctx context.Context, dsn string, migrations []migrate.Migration) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_, err = (&migrate.Migrator{DB: migrate.Postgres{Conn: conn}, Migrations: migrations}).Up(ctx)
	return err
}

// withDatabase заменяет имя базы в URL подключения. pgx.ConnConfig.ConnString для этого не
// подходит: он возвращает исходную строку и не учитывает изменения полей конфигурации.
func withDatabase(baseURL, name string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		// Ошибку разбора не выводим: в строке может быть пароль.
		return "", fmt.Errorf("the database URL must start with postgres:// or postgresql://")
	}
	u.Path, u.RawPath = "/"+name, ""
	q := u.Query()
	q.Del("dbname") // параметр запроса перекрыл бы путь
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func quote(name string) string { return pgx.Identifier{name}.Sanitize() }
