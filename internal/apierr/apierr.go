// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package apierr даёт ошибкам машинный код, по которому клиент принимает решения (ADR-0059).
//
// Текст ошибки остаётся английским и предназначен только для показа и перевода (ADR-0014): решения по подстроке
// текста недопустимы, потому что посторонняя ошибка (реестра контейнеров, git) может содержать ту же фразу.
// Код стабилен: его переименование ломает клиента, поэтому все коды перечислены здесь и в ADR-0059.
// Пакет без зависимостей, чтобы им мог пользоваться любой слой.
package apierr

import (
	"encoding/json"
	"errors"
)

// Коды ошибок, по которым клиент принимает решения. Формат: нижний регистр с подчёркиванием, как у кодов
// веб-сервера (unauthenticated, forbidden, not_found, …). Список зеркалируется во фронтенде
// (frontend/src/platform/apiError.ts); соответствие проверяют тесты с обеих сторон.
const (
	Unauthenticated        = "unauthenticated"          // нет сессии (auth.ErrNotAuthenticated)
	CredentialRejected     = "credential_rejected"      // учётные данные отклонены (credential.ErrAnswerRejected)
	ChallengeExpired       = "challenge_expired"        // вызов входа истёк (credential.ErrChallengeExpired)
	GrantInvalid           = "grant_invalid"            // сохранённый вход недействителен (credential.ErrInvalidGrant)
	AnswerInvalid          = "answer_invalid"           // ввод непригоден, не неверный пароль (credential.ErrInvalidAnswer)
	AuthServiceUnavailable = "auth_service_unavailable" // сервис входа недоступен (credential.ErrServiceUnavailable)
	ArgoTokenNotSet        = "argo_token_not_set"       // не задан токен Argo CD API (k8s.ErrArgoTokenNotSet)
	AutonomyUnknownOutcome = "autonomy_unknown_outcome" // внешний dispatch мог выполниться; требуется reconciliation
)

// Codes — все коды, по которым клиент принимает решения, в порядке объявления.
var Codes = []string{
	Unauthenticated, CredentialRejected, ChallengeExpired, GrantInvalid, AnswerInvalid, AuthServiceUnavailable, ArgoTokenNotSet, AutonomyUnknownOutcome,
}

// Coder — ошибка с машинным кодом. Типизированные ошибки реализуют его сами; сентинелы помечаются WithCode.
type Coder interface{ ErrorCode() string }

type codedError struct {
	code string
	err  error
}

func (e *codedError) Error() string     { return e.err.Error() }
func (e *codedError) Unwrap() error     { return e.err }
func (e *codedError) ErrorCode() string { return e.code }

// WithCode помечает ошибку кодом; WithCode(code, nil) возвращает nil. Текст и errors.Is/As не меняются.
func WithCode(code string, err error) error {
	if err == nil {
		return nil
	}
	return &codedError{code: code, err: err}
}

// CodeOf возвращает код первой помеченной ошибки в цепочке err или "".
func CodeOf(err error) string {
	var c Coder
	if errors.As(err, &c) {
		return c.ErrorCode()
	}
	return ""
}

// Формат конверта на десктопе. Wails v2 передаёт ошибку метода строкой; JS-рантайм превращает значение
// не-строку в Error("[object Object]"), поэтому объект отдать нельзя, а код едет внутри строки.
const envelopeVersion = 1

type envelope struct {
	V       int    `json:"v"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Envelope формирует значение ошибки для оболочки Wails (options.App.ErrorFormatter): строка JSON с версией,
// кодом и исходным текстом. Ошибка без кода получает код "error", как в веб-режиме.
func Envelope(err error) string {
	if err == nil {
		return ""
	}
	code := CodeOf(err)
	if code == "" {
		code = "error"
	}
	b, merr := json.Marshal(envelope{V: envelopeVersion, Code: code, Message: err.Error()})
	if merr != nil { // недостижимо для трёх строковых полей; на крайний случай отдаём текст как есть
		return err.Error()
	}
	return string(b)
}
