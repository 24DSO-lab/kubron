# ADR-0066: Точный Kubernetes API Resource в Action target constraints

- Статус: Implemented (2026-12-26)  
**Дата:** 2026-12-04  
**Связано:** ADR-0040, ADR-0043, ADR-0053, ADR-0055, ADR-0065

## Контекст

Kubernetes Kind не является достаточным идентификатором API endpoint. Один Kind может обслуживаться несколькими API resources, а преобразование Kind в plural resource через эвристику создаёт риск вызова неверного endpoint. Target Snapshot уже хранит точное API Resource и запрещает выводить его из Kind, но Action Catalog ранее описывал только Group/Version/Kind/Scope.

## Решение

1. `ResourceKind` в Action Catalog включает обязательное поле `Resource`.
2. Для актуального Action contract отсутствие точного Resource считается ошибкой валидации.
3. Resource входит в canonical catalog digest и сортировку определений; изменение resource меняет версию каталога.
4. Desktop resolver сравнивает Group, Version, Kind и Resource с точной identity из Target Snapshot. Никакой pluralization или lookup по одному Kind не выполняется.
5. Версия Action contract повышена до 4. Старые historical definitions не становятся пригодными для новых Plan; существующие immutable Plan сохраняют собственный catalog digest и остаются историческими данными.

## Последствия

- Все новые Action definitions обязаны указывать точное API Resource.
- Тесты каталога проверяют отказ при пропущенном Resource.
- Неподдерживаемые и исторические definitions остаются fail-closed.


## Статус реализации (2026-12-26)

`ResourceKind.Resource` стал обязательным полем текущего Action contract (версия 4), входит в trusted catalog definition и проверяется при валидации. Built-in Actions указывают точный Kubernetes API resource; resolver сравнивает его с Target Snapshot без pluralization по Kind. Регрессия `TestCurrentActionContractRequiresExactTargetResourceName` проверяет отказ при отсутствии Resource. Полный CI Phase 5 PR #385 прошёл.
