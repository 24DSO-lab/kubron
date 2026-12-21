# Фронтенд: Vue/TS, i18n, тесты

## Стек и команды (в каталоге `frontend/`)
- Vue 3 + TypeScript + Vite; проверка типов — `npm run build` (`vue-tsc --noEmit && vite build`).
- `npm test` — Vitest; `npm run lint` — ESLint (`eslint.config.js`, flat-config: `js.recommended`, `tseslint.recommended`, `vue/flat-essential`).
- `npm run i18n:check` — `scripts/i18n-check.mjs` (паритет ключей, плейсхолдеры, ссылки на несуществующие ключи, кириллица в коде, необъявленные Go-ошибки).
- e2e — Playwright: `test:e2e`, `test:e2e:pg`, `test:e2e:ha`. Все три гоняются в CI.
- Перед Go-проверками без сборки фронтенда: `mkdir -p frontend/dist && touch frontend/dist/.keep` — `main.go` встраивает `frontend/dist`.

## Тексты и локализация
- **Никакого пользовательского текста в коде**, ни в `<template>`, ни в `.ts`, ни в тостах/`confirm`: ключ в `frontend/src/i18n/locales/en/<раздел>.json` + `t('раздел.ключ')`.
- Ключи добавляются **во все языки** (`en`, `ru`, `cn`) с одинаковыми плейсхолдерами. Английский — источник.
- Кириллица в коде запрещена (в комментариях допустима).
- Имя файла локали = пространство имён (`incidentsMetrics.json` → `incidentsMetrics.*`) — см. `frontend/src/i18n/locales/README.md`; владельцы правят только свои файлы.
- Не вызывай `t()` на верхнем уровне модуля — только в функциях, `computed`, рендере.
- Даты и числа — через `frontend/src/i18n/format.ts`, не `toLocaleString('ru-RU')`.
- `v-html` с переводами запрещён; разметка внутри текста — `<i18n-t>`.
- Не переводить: имена объектов Kubernetes, поля YAML, статусы API, бренды.

## Ошибки бэкенда
- Показ — `errorText(e)` (`frontend/src/composables/errorText.ts`); перевод шаблонов — `frontend/src/i18n/backendErrors.ts` + `locales/*/backend.json`.
- Решения (потеря сессии, отклонённые учётные данные) — **только по коду ошибки** (`frontend/src/platform/apiError.ts`, ADR-0059), никогда по подстроке текста.

## Тесты
- Юнит-тесты не зависят от русского текста: работают на английском (локаль по умолчанию); e2e выставляет локаль явно.
- Проверяй роли и `data-testid` вместо строк. `data-testid` уже используется в ~80 файлах — следуй этому.
- Новый компонент/композабл с логикой — с тестом `*.test.ts` рядом.

## Важное
- `frontend/wailsjs/**` генерируется Wails — не редактировать, не коммитить правки вручную.
- Логика платформы (транспорт, потоки, терминал) живёт в `frontend/src/platform/*` с web-вариантами (`*.web.ts`); при правке десктопного варианта проверь и web-вариант.
