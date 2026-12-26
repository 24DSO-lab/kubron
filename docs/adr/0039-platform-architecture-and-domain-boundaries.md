# ADR-0039: Единая архитектура Kubron и Desktop/Web parity

- Статус: In Progress
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0001…0014, 0026, 0039, 0059, 0061, 0070

## Решение

Kubron — единый Kubernetes Operations & Intelligence продукт с двумя полноценными оболочками: Desktop (Wails + локальный Go runtime) и Web (браузер + HTTP/RPC + серверный Go runtime). **Вся поддерживаемая функциональность и её семантика доступны в обеих оболочках; единственное продуктовое исключение — интерактивные команды/терминалы и другие функции, прямо зависящие от локального shell/TTY.** Различия окружения реализуются адаптерами и capabilities, а не разными продуктовыми правилами или урезанными доменами.

### Архитектура и зависимости

- Один общий Go Application Core и одна frontend codebase. Desktop и Web — оболочки, а не отдельные продукты и не параллельные реализации.
- Domain services не зависят от Wails, HTTP, Vue или конкретного persistence adapter. Платформенные возможности доступны через Platform/capabilities и frontend platform layer.
- Web использует HTTP RPC и WebSocket для событий/потоков; Desktop использует Wails bindings. Transport не является источником полномочий.
- Web session views имеют явное владение зависимостями; process-owned worker, file lock и process lifecycle не копируются в пользовательские views.
- Один общий Cluster Manager и connection pool; сессионные views изолируют active cluster и принадлежащие сессии ресурсы.
- UI хранит только персональные настройки представления локально. Авторизация, policy, approvals, Plan/Run и состояние операций определяются backend.

### Persistence и runtime ownership

- Desktop standalone работает без Kubron Server: локальные данные и доменные repositories используют File backend, общий Revision Coordinator и process lock. Гарантия File backend — один процесс Desktop, не HA и не несколько процессов.
- Web использует PostgreSQL для tenant-owned state, durable Runs, sessions и межрепличной согласованности. PostgreSQL — обязательный backend для Web HA.
- Это разные persistence adapters общих доменных контрактов. File и PostgreSQL не обязаны иметь одинаковый внутренний механизм блокировок, но обязаны обеспечивать одинаковые authorization и business semantics.
- Desktop фоновые задачи принадлежат процессу приложения: работают при свёрнутом окне и заблокированной ОС, прекращаются при завершении процесса; после следующего запуска требуется recovery/reconciliation. Не создавать Windows Service, systemd service, launch daemon или другой постоянно работающий Desktop daemon.
- Web workers принадлежат серверному runtime и не зависят от browser tab, HTTP request или Desktop.

### Продуктовые границы

- Desktop-only standalone — полноценный режим, а не demo/client mode. Kubron Server не является обязательной зависимостью для локальных кластеров и поддерживаемых локальных сценариев.
- Desktop Server mode — дополнительная возможность управлять server-owned ресурсами и Runs; она не заменяет и не отключает Desktop-local функциональность.
- Синхронизация локальных Desktop schedules/data с Web не предполагается автоматически. Это отдельный контракт, если он понадобится.
- Лицензия проекта — Apache-2.0; DCO остаётся действующим процессом вклада.

## Текущее состояние и разрыв

Общий Application Core, Desktop File graph, Web PostgreSQL runtime, Desktop process-scoped Run Engine и native Desktop-to-Server transport существуют. Однако Autonomous parity пока не достигнут: production Scale allowlist подключён в Web Plan-bound runtime (PR #456), тогда как Desktop runtime создаётся с пустым production registry и не получает Phase 6 atomic boundary, dispatch trust, Budget lifecycle и Autonomous evidence. Это дефект полноты реализации, а не принятое ограничение Desktop продукта.

ADR остаётся In Progress до завершения parity по ADR-0072. До этого Desktop не должен показывать/исполнять неподдерживаемые Autonomous Actions; fail-closed поведение обязательно.

## Запрещено

- Требовать Kubron Server или Web UI для Desktop-only сценариев.
- Создавать второй domain core, второй Run Engine или постоянно работающий Desktop daemon.
- Убирать функцию из Desktop только потому, что её первая реализация появилась в Web.
- Считать UI capability flag или скрытие кнопки доказательством авторизации.
- Подменять недостающую File реализацию серверным вызовом без явного server-owned workflow.

## Историческая трассировка

Архитектурные детали прежних ADR-0001…0014, 0026, 0059, 0061 и 0070 сведены сюда. Текущие продуктовые исключения и пробелы перечислены явно; старые формулировки больше не являются независимыми нормативными решениями.

### RPC, events и localization contract

- Web RPC использует единый endpoint POST /api/rpc/{method} с типизированным allowlist экспортируемых методов; события и streaming идут через WebSocket. Wails bindings и Web RPC вызывают один Application Core contract.
- Event delivery адресуется владельцу: session, cluster или resource owner. Stream/terminal/log IDs создаёт доверенный backend; client-supplied ID не даёт права читать чужой поток. События — уведомления, после reconnect клиент перечитывает durable state с повторной авторизацией.
- Английский — базовый язык/fallback; frontend локализует все пользовательские строки через единый i18n layer. Go backend возвращает английские ошибки и стабильные machine-readable error codes; frontend принимает решения по code, никогда по тексту ошибки. Нельзя hardcode user-facing text в компонентах или backend domain.
- Personal UI preferences (locale, theme, density и подобные настройки) принадлежат конкретному user/browser view и не становятся Organization policy или shared application state.
