# 07 — Child Plan и Execution Identity для каждого кластера

Реализовать для каждого child Run независимое исполнение в пределах одного кластера с отдельной авторизацией.

1. Каждый child Run должен относиться ровно к одному cluster scope.
2. Независимо разрешать Target, ownership, grants, delegation, credentials, policy и authorization для каждого child.
3. Явно назначать Execution Identity конкретному child. Не наследовать identity Parent или соседнего child.
4. Включать CredentialBinding в immutable Plan и Approval этого child.
5. Изменения identity, credentials, delegation, Target Snapshot или policy не должны менять уже committed Plan.
6. Для Cross-Team targets требовать явную действующую delegation для конкретного ServicePrincipal и scope.
7. Владение Parent не заменяет владение Team дочернего ресурса.
8. Отклонять наборы targets из нескольких кластеров внутри одного child Plan.
9. Проверять cluster uniqueness и точную target identity на серверной стороне.
10. Сохранять canonical Plan digest, revision vector и все существующие security gates.

Тесты: разные identities на разных кластерах, попытка наследования identity, подмена ClusterID, изменение credentials, отзыв delegation, разные Team owners, устаревшие target/policy и отклонение multi-cluster child.

Результат: per-cluster Plan/Identity pipeline и тесты изоляции.
