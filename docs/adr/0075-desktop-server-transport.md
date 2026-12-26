# ADR-0075: Optional native Desktop-to-Server transport

- Статус: Implemented
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0075, 0079 (remote configuration transport aspects)

## Решение

Desktop может подключаться к явно настроенному Kubron Server для работы с server-owned resources, observation и configuration. Это дополнительный режим, а не prerequisite для Desktop standalone и не механизм исполнения Desktop-local Runs.

- Native HTTP(S) client, системный браузер и OIDC Authorization Code + PKCE; access token предназначен именно для Kubron Server API. Local Desktop session, browser cookie, CSRF token и kubeconfig не являются remote API credentials.
- Server проверяет issuer, audience, signature/introspection, expiry/revocation и актуальную server-side authorization. Client-supplied tenant/owner/role не являются authority.
- Только HTTPS для удалённого сервера, строгая TLS hostname verification, redirects/cross-origin token forwarding запрещены. Refresh credentials — только OS credential vault; при отсутствии безопасного vault допускается memory-only session.
- Remote configuration mutations вызывают документированные server APIs/domain services с idempotency key, CAS revision и Critical Audit. Unknown после timeout разрешается readback по тому же key; повтор с новым key запрещён.
- Web-owned Runs продолжаются после закрытия Desktop. Desktop только наблюдает подтверждённое server state.
- Desktop-local clusters, Plans, Runs и Autonomous runtime не становятся server-owned автоматически. Local standalone сохраняет собственные File persistence и process lifecycle.
- Organization-owned Policy/Profile/Binding writes доступны через защищённый server route; Team-owned writes не добавляются без отдельного authorization contract.

## Запрещено

Remote Web UI внутри Wails WebView, browser-cookie transport, пересылка local identity на server API, insecure TLS fallback, автоматическая смена server origin и сохранение refresh token в plaintext.
