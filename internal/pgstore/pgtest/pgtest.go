// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package pgtest предоставляет хелперы для тестов internal/pgstore:
// изолированная PostgreSQL-БД на тест, созданная из шаблона через
// CREATE DATABASE ... TEMPLATE. Это позволяет запускать тесты параллельно
// (t.Parallel) без конфликтов на схему public.
package pgtest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// NewTestDB создаёт отдельную базу данных для теста из шаблона, указанного
// в templateDSN (обычно KUBRON_TEST_DATABASE_URL, указывающий на БД-шаблон с
// уже применёнными миграциями). Вызывает t.Setenv("KUBRON_TEST_DATABASE_URL",
// ...), поэтому прямые os.Getenv("KUBRON_TEST_DATABASE_URL") внутри теста
// получают DSN изолированной базы. Регистрирует t.Cleanup, который завершает
// соединения и удаляет базу после теста. Возвращает DSN тестовой базы.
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

	// Завершить соединения к целевой базе на случай повторного прогона.
	_, _ = admin.Exec(context.Background(), `
		SELECT pg_terminate_backend(pid)
		FROM pg_stat_activity
		WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)

	dropIdent := pgx.Identifier{dbName}.Sanitize()
	if _, err := admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+dropIdent); err != nil {
		t.Fatalf("удаление старой тестовой базы %q: %v", dbName, err)
	}

	// Завершить соединения к шаблонной базе, иначе CREATE DATABASE ... TEMPLATE
	// упадёт с «database is being accessed by other users».
	_, _ = admin.Exec(context.Background(), `
		SELECT pg_terminate_backend(pid)
		FROM pg_stat_activity
		WHERE datname = $1 AND pid <> pg_backend_pid()`, templateDB)

	templateIdent := pgx.Identifier{templateDB}.Sanitize()
	createIdent := pgx.Identifier{dbName}.Sanitize()
	query := fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, createIdent, templateIdent)
	if _, err := admin.Exec(context.Background(), query); err != nil {
		t.Fatalf("создание тестовой базы %q из шаблона %q: %v", dbName, templateDB, err)
	}

	perTestCfg := *cfg
	perTestCfg.Database = dbName
	perTestDSN := perTestCfg.ConnString()

	// Прямые os.Getenv("KUBRON_TEST_DATABASE_URL") в этом тесте получат изолированную БД.
	t.Setenv("KUBRON_TEST_DATABASE_URL", perTestDSN)

	t.Cleanup(func() {
		admin2, err := pgx.Connect(context.Background(), adminDSN)
		if err != nil {
			t.Errorf("повторное подключение к postgres для очистки: %v", err)
			return
		}
		defer admin2.Close(context.Background())

		_, _ = admin2.Exec(context.Background(), `
			SELECT pg_terminate_backend(pid)
			FROM pg_stat_activity
			WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		if _, err := admin2.Exec(context.Background(), `DROP DATABASE `+dropIdent); err != nil {
			t.Errorf("удаление тестовой базы %q: %v", dbName, err)
		}
	})

	return perTestDSN
}

// sanitizeDBName превращает t.Name() в допустимое имя базы PostgreSQL: только
// буквы, цифры и подчёркивание, обрезая до 63 байт. Имя уникально внутри одного
// прогона тестового бинарника, потому что t.Name() включает полный путь теста.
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
	if len(b) > 63 {
		b = b[:63]
	}
	return string(b)
}
