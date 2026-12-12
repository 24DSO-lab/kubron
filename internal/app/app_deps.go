// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/clusterhealth"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/incident"
	"github.com/24DSO-lab/kubron/internal/pfproxy"
	"github.com/24DSO-lab/kubron/internal/readiness"
	"github.com/24DSO-lab/kubron/internal/replicaevents"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/update"
)

// processDeps — зависимости уровня процесса. Корень App создаёт их при запуске, а каждый вид веб-сессии получает
// их снимок (NewSessionView копирует именно эту структуру, а не весь App), поэтому вид не наследует ничего, что
// не перечислено здесь.
//
// В группу попадает только то, что либо неизменно после запуска (значения, функции, адреса), либо потокобезопасно
// и рассчитано на общее использование (хранилища, лимитеры, сервисы, монитор). Изменяемое состояние одного
// пользователя сюда не добавляют: оно принадлежит виду (см. блок «Принадлежат виду» в App), а ресурс, которым
// владеет только корень, остаётся полем App без включения в этот снимок. Тест TestAppFieldOwnership требует
// отнести к одной из групп каждое новое поле App.
type processDeps struct {
	platform Platform
	audit    *audit.Logger
	authErr  error
	dir      auth.Directory // команды и участники; nil вне сервисного режима
	store    store.Store    // общее хранилище настроек и данных

	webOIDCRedirectURL string // публичный callback URL; задаётся серверной оболочкой до запуска
	// updates — проверка новых версий (ADR-0028). nil — оболочка проверку не подключала (тесты).
	updates *update.Checker
	// incidents — сервис расследований Kubron Intelligence (ADR-0024). nil — оболочка сервис не подключала (тесты):
	// методы Incident* отвечают ошибкой.
	incidents *incident.Service
	// Port-forward в вебе (ADR-0017): режим и прокси; задаются до создания видов (SetPortForwardMode/Proxy).
	pfMode    string
	pfService *pfproxy.Service
	// Сообщения между репликами (ADR-0016): publish отправляет их другим репликам (nil — реплика одна),
	// health — монитор проверок кластеров (для немедленного чтения результатов лидера).
	publish func(replicaevents.Message)
	health  *clusterhealth.Monitor
	// replicaID — идентификатор этой реплики (ADR-0016): потоки терминала и логов несут его в идентификаторе, чужие
	// отклоняются. Пусто — реплика одна (десктоп, режим без PostgreSQL): идентификаторы принимаются любые.
	replicaID string
	// interactive — отключённые администратором терминалы и оболочка узла (KUBRON_DISABLE_*).
	interactive InteractivePolicy
	// broker — вход в кластеры (ADR-0018); nil — старый путь без вызовов.
	broker credential.Broker
	// readiness — Upgrade Readiness (ADR-0025); readinessErr — почему сервис не создан.
	readiness    *readiness.Service
	readinessErr error
	// gkeOAuth — хранилище настройки OAuth-клиента Google (только десктоп); gkeOAuthActive — клиент, с которым
	// собран запущенный broker.
	gkeOAuth       *GKEOAuthStore
	gkeOAuthActive string
	bugReport      *bugReportService // доставка отчётов «Сообщить об ошибке»: почта, relay, очередь
	rev            *revocations      // отозванные личные входы реплики
	// limitUser и limitIDP ограничивают попытки AnswerChallenge на пользователя и на провайдера входа; nil — без лимита.
	limitUser, limitIDP AttemptLimiter
	// finish подменяется в тестах: подключение и проверка кластера после успешного входа.
	finish func(clusterID string) error

	planCatalog   *actioncatalog.Catalog
	criticalAudit audit.CriticalRecorder
}
