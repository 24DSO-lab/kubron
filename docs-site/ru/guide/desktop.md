# Desktop-версия

Desktop-версия запускает Kubron непосредственно на вашем компьютере. Это самый быстрый способ начать работу с Kubernetes без развёртывания и обслуживания собственного сервера. Руководство проведёт вас от скачанного файла до работающего Kubron в **Windows**, **macOS** или **Linux**.

Сначала проверьте [системные требования](/ru/guide/installation#системные-требования) и [проверьте загрузку](/ru/guide/installation#проверка-загрузки) перед запуском.

[[toc]]

## Скачать

Откройте [GitHub Releases](https://github.com/24DSO-lab/kubron/releases) и скачайте сборку для своей операционной системы:

| Платформа | Пакет |
|---|---|
| Windows (x64) | `Kubron_v<версия>_windows-amd64.zip` |
| macOS (Apple Silicon + Intel) | `Kubron_v<версия>_macos-universal.zip` |
| Linux (x64) | `Kubron_v<версия>_linux-amd64.tar.gz` |
| Linux (Debian/Ubuntu) | `kubron_<версия>_amd64.deb` |

Контрольные суммы лежат в `SHA256SUMS.txt`, к файлам релиза прилагается provenance сборки. См. [Проверка загрузки](/ru/guide/installation#проверка-загрузки).

## Windows

### Требования

- Windows 10 или 11, 64-разрядная.
- Microsoft Edge WebView2 Runtime. Он входит в Windows 11 и в актуальную Windows 10. Если его нет, приложение не сможет отрисовать окно: установите *Evergreen Runtime* с сайта [Microsoft](https://developer.microsoft.com/microsoft-edge/webview2/) и запустите Kubron снова.

### Шаги

1. Скачайте `Kubron_v<версия>_windows-amd64.zip` со страницы [Releases](https://github.com/24DSO-lab/kubron/releases).
2. *(Рекомендуется)* Проверьте файл: [контрольная сумма и происхождение](/ru/guide/installation#проверка-загрузки).
3. Щёлкните zip правой кнопкой, откройте **Свойства** и, если есть такая опция, отметьте **Разблокировать**. Или выполните в PowerShell:

   ```powershell
   Unblock-File .\Kubron_v1.2.0_windows-amd64.zip
   ```

4. Распакуйте архив. В нём один файл, `Kubron.exe`. Поместите его в удобную папку, например `C:\Tools\Kubron\` или `%LOCALAPPDATA%\Programs\Kubron\`.
5. Дважды щёлкните `Kubron.exe`.

   Если появится **Windows защитила ваш компьютер** (SmartScreen), нажмите **Подробнее → Выполнить в любом случае**. Для сборок, ещё не подписанных сертификатом, это ожидаемо.

6. *(Необязательно)* Закрепите `Kubron.exe` в меню «Пуск» или создайте ярлык на рабочем столе.

Установщика нет, в реестр ничего не пишется. Данные Kubron хранит в `%USERPROFILE%\.kubron`.

## macOS

### Требования

- Mac на Apple Silicon или Intel. Загрузка — одна универсальная сборка.

### Шаги

1. Скачайте `Kubron_v<версия>_macos-universal.zip`.
2. *(Рекомендуется)* Проверьте файл: [контрольная сумма и происхождение](/ru/guide/installation#проверка-загрузки).
3. Дважды щёлкните zip, чтобы получить `Kubron.app`, и перетащите его в **Программы** (Applications).
4. Первый запуск будет заблокирован, потому что приложение пока не нотаризовано. Сделайте **одно** из следующего:

   - В Finder **щёлкните правой кнопкой** (или Control-клик) по `Kubron.app` → **Открыть** → **Открыть** в диалоге.
   - Или снимите флаг карантина в Терминале:

     ```bash
     xattr -dr com.apple.quarantine /Applications/Kubron.app
     ```

   - Или, если macOS пишет, что приложение «невозможно открыть», зайдите в **Системные настройки → Конфиденциальность и безопасность**, найдите сообщение про Kubron и нажмите **Всё равно открыть**.

5. После первого успешного запуска macOS запомнит ваш выбор, и Kubron будет открываться как обычно.

Данные Kubron хранит в `~/.kubron`.

## Linux

Kubron нужны **GTK 3** и **WebKitGTK 4.1**. Выберите способ установки для вашего дистрибутива.

### Debian, Ubuntu и производные (`.deb`)

Пакет объявляет свои зависимости (`libgtk-3-0`, `libwebkit2gtk-4.1-0`), поэтому `apt` установит всё необходимое.

```bash
sudo apt install ./kubron_1.2.0_amd64.deb
```

Укажите путь к скачанному файлу. Установка через `apt install ./file.deb` (а не `dpkg -i`) сама разрешает зависимости.

Пакет устанавливает:

| Путь | Назначение |
|---|---|
| `/usr/bin/kubron` | Приложение |
| `/usr/share/applications/kubron.desktop` | Пункт меню приложений (категория *Development*) |
| `/usr/share/icons/hicolor/512x512/apps/kubron.png` | Иконка |
| `/usr/share/doc/kubron/` | `LICENSE` и `NOTICE` |

Запустите из меню приложений или командой `kubron` в терминале.

Для обновления установите новый `.deb` тем же способом. Данные в `~/.kubron` не затрагиваются. Удаление:

```bash
sudo apt remove kubron
```

### Другие дистрибутивы (`.tar.gz`)

1. Установите библиотеки времени выполнения:

   ::: code-group

   ```bash [Fedora / RHEL]
   sudo dnf install gtk3 webkit2gtk4.1
   ```

   ```bash [Arch / Manjaro]
   sudo pacman -S gtk3 webkit2gtk-4.1
   ```

   ```bash [openSUSE]
   sudo zypper install libgtk-3-0 libwebkit2gtk-4_1-0
   ```

   ```bash [Debian / Ubuntu]
   sudo apt install libgtk-3-0 libwebkit2gtk-4.1-0
   ```

   :::

   Названия пакетов немного различаются между дистрибутивами и версиями. Если имя не найдено, поищите в менеджере пакетов `webkit2gtk` и выберите вариант **4.1**.

2. Распакуйте архив. В нём один исполняемый файл `Kubron`:

   ```bash
   tar -xzf Kubron_v1.2.0_linux-amd64.tar.gz
   chmod +x Kubron
   ./Kubron
   ```

3. *(Необязательно)* Установите для своего пользователя, чтобы файл был в `PATH`:

   ```bash
   mkdir -p ~/.local/bin
   install -m 0755 Kubron ~/.local/bin/kubron
   ```

4. *(Необязательно)* Добавьте пункт меню. Создайте `~/.local/share/applications/kubron.desktop`:

   ```ini
   [Desktop Entry]
   Type=Application
   Name=Kubron
   GenericName=Kubernetes Operations Workspace
   Comment=Workspace for Kubernetes operations across clusters
   Exec=%h/.local/bin/kubron
   Terminal=false
   Categories=Development;System;
   Keywords=kubernetes;k8s;cluster;kubectl;
   StartupWMClass=Kubron
   ```

   Некоторые окружения рабочего стола не раскрывают `%h`. Если пункт не запускается, пропишите абсолютный путь, например `/home/alex/.local/bin/kubron`.

Для обновления замените исполняемый файл новым. Для удаления удалите его и файл `.desktop`.

## Первый запуск

При первом старте пользователей ещё нет, поэтому Kubron просит создать локального администратора.

1. Открывается экран **Welcome to Kubron**. При желании выберите язык интерфейса в углу; по умолчанию он следует языку системы.
2. Введите **имя пользователя**: 3–32 символа, латинские буквы, цифры, `.`, `-` и `_`.
3. Введите **пароль** не короче 8 символов и подтвердите его.
4. Нажмите **Create administrator**. Вы вошли.

После этого при запуске Kubron показывает форму входа. Учётная запись существует только на вашем компьютере: это не онлайн-аккаунт, и ничего никуда не отправляется.

::: tip Автовыход
Для безопасности Kubron завершает сеанс после периода бездействия (по умолчанию 15 минут; администратор может изменить срок или отключить автовыход). При этом закрываются и открытые терминалы, port-forward и потоки логов.
:::

Дальше: [добавьте первый кластер](/ru/guide/first-cluster).

## Где Kubron хранит данные

Всё лежит в одной папке в вашем домашнем каталоге:

| ОС | Расположение |
|---|---|
| Linux, macOS | `~/.kubron` |
| Windows | `%USERPROFILE%\.kubron` |

| Элемент | Примечания |
|---|---|
| `config.json` | Настройки интерфейса, например тема и последний активный кластер |
| `users.json` | Локальные учётные записи |
| `clusters/` | Kubeconfig добавленных кластеров, а также их имена, цвета и теги |
| `updates.json` | Включена ли ежедневная проверка обновлений и последний результат |
| `bugreport.json` | Необязательные настройки почтового сервера для [отчётов о проблемах](/ru/features/bug-reports); пароль зашифрован |
| `bugreports/` | Отчёты, которые пока не удалось отправить и которые ждут связи |

Kubron создаёт папку так, чтобы войти в неё мог только ваш пользователь (`0700`), и записывает конфигурацию с правами только для владельца. Исходный kubeconfig (например, `~/.kube/config`) не изменяется.

**Резервная копия:** скопируйте папку целиком при закрытом Kubron. **Сброс:** закройте Kubron и удалите папку; следующий запуск будет как первая установка.

## Обновление и удаление

| | Windows | macOS | Linux `.deb` | Linux `.tar.gz` |
|---|---|---|---|---|
| **Обновление** | Заменить `Kubron.exe` | Заменить `Kubron.app` в Программах | `sudo apt install ./new.deb` | Заменить файл `Kubron` |
| **Удаление** | Удалить `Kubron.exe` | Перетащить `Kubron.app` в Корзину | `sudo apt remove kubron` | Удалить файл |

Раз в сутки Kubron проверяет, не вышла ли новая версия, и показывает, как обновиться; сам обновления он не устанавливает. См. [Версия и обновления](/ru/features/updates). Кластеры и учётная запись остаются в `~/.kubron` при обновлениях. Удаляйте эту папку, только если хотите стереть и свои данные. Перед переходом между мажорными версиями прочитайте [журнал изменений](https://github.com/24DSO-lab/kubron/blob/master/CHANGELOG.md).

## Если что-то не работает

### Windows: «Windows защитила ваш компьютер»
SmartScreen предупреждает о приложениях без сертификата подписи кода. Нажмите **Подробнее → Выполнить в любом случае**. Если нужна уверенность, сначала выполните [проверку суммы и происхождения](/ru/guide/installation#проверка-загрузки).

### Windows: окно пустое или приложение сразу закрывается
Установите или восстановите **WebView2 Runtime** (см. [Требования](#требования)). Убедитесь также, что файл распакован из zip: запуск `Kubron.exe` из окна просмотра архива может не сработать.

### macOS: «Kubron повреждён» или «невозможно открыть, так как разработчик не может быть проверен»
Это реакция Gatekeeper на флаг карантина. Используйте способ с правой кнопкой **Открыть** или выполните `xattr -dr com.apple.quarantine /Applications/Kubron.app`, как показано выше.

### Linux: ошибка про `libwebkit2gtk-4.1.so.0` или `libgtk-3.so.0`
Не хватает библиотеки времени выполнения. Установите пакеты из шагов выше, затем проверьте, чего ещё нет:

```bash
ldd ./Kubron | grep "not found"
```

Если в системе есть только `libwebkit2gtk-4.0` (старые дистрибутивы), ваш дистрибутив слишком старый для текущих сборок. Используйте более новую версию дистрибутива или [соберите из исходников](/ru/guide/build-from-source).

### Linux: окно открывается, но пустое или с артефактами
Некоторые сочетания GPU и Wayland ломают отрисовку WebKitGTK. Попробуйте запустить Kubron с отключённым DMA-BUF-рендерером:

```bash
WEBKIT_DISABLE_DMABUF_RENDERER=1 kubron
```

Если помогло, добавьте это в строку `Exec=` вашего `.desktop`-файла: `env WEBKIT_DISABLE_DMABUF_RENDERER=1 kubron`.

### Кластер не подключается, а kubeconfig использует `exec`
В Azure AKS (`kubelogin`), AWS EKS и Google GKE Kubron входит сам. Для любого другого `exec`-плагина Kubron показывает команду, аргументы и имена переменных окружения и просит подтвердить локальный запуск. Плагин должен быть установлен и находиться в `PATH`, который видит приложение. Программы, запущенные из Dock macOS или из меню Linux, не всегда наследуют `PATH` вашей оболочки: запустите Kubron из терминала для проверки либо пропишите в kubeconfig полный путь к команде плагина. Выбор **Always for this kubeconfig** запоминается в файле `exec-trust.json` в [папке данных](#где-kubron-хранит-данные); удалите файл, чтобы забыть все решения. См. [Подключение к Kubernetes](/ru/features/cluster-auth).

### «Sign-in unavailable»: файл пользователей не удалось прочитать
Kubron не смог прочитать `~/.kubron/users.json` и остаётся закрытым, чтобы не рисковать вашими данными. Восстановите файл из резервной копии. См. [Где Kubron хранит данные](#где-kubron-хранит-данные).

### Остались вопросы?
Откройте issue на [GitHub](https://github.com/24DSO-lab/kubron/issues/new/choose). Укажите версию ОС, версию Kubron и что вы уже пробовали.

## Подключение кластера

После первого запуска добавьте кластер через **Settings → Clusters** или переключатель кластеров. См. [Первый кластер](/ru/guide/first-cluster).

## Что дальше

- [Возможности продукта](/ru/features/)
- [Горячие клавиши](/ru/guide/shortcuts)
- [Выбрать другую версию](/ru/guide/getting-started)


## Автономная обработка Trigger в Desktop (расширенная настройка)

Автономная обработка Trigger в Desktop включается явно. Receipt worker работает внутри процесса Kubron Desktop; Kubron Server и фоновый системный daemon не требуются. Текущий список разрешённых mutating-действий Desktop ограничен проверенным действием `kubernetes.deployment.scale@1`. Настройка processor не включает другие действия.

### Processor principal и processing Grant

Войдите под локальным администратором с правом **Cluster management**. Processor должен быть реальным активным ServicePrincipal, принадлежащим локальной Organization (`local`) и не иметь владельца-Team. Не копируйте ID из примеров и не создавайте фиктивную identity.

Wails App предоставляет следующие административные методы с аудитом (отдельного экрана настройки в Settings пока нет):

1. Создайте principal методом `CreateDesktopTriggerProcessorPrincipal(mutationID)`. Сохраните возвращённое поле `id`: именно его нужно указать в переменной окружения ниже.
2. Создайте processing Grant для конкретного кластера методом `CreateDesktopTriggerProcessingGrant(principalID, clusterID, expiresAt, mutationID)`. Grant ограничен зарезервированной операцией/действием Trigger processing и выбранным локальным кластером. Укажите реальный ID кластера и будущую дату истечения в формате RFC3339.
3. Сохраните ID и revision principal и Grant в эксплуатационных записях. Методы создания и отзыва используют существующие Identity/Authorization services и Critical Audit; не редактируйте файлы Kubron вручную.

Execution principal Trigger Source — отдельная identity. У неё независимо должны быть Action-specific Grant и credential binding, необходимые выбранному действию. Также ей нужен короткоживущий локальный LocalPermissionGrant `operate` для целевого кластера. Он создаётся методом `CreateDesktopLocalPermissionGrant(sourcePrincipalID, clusterID, expiresAt, mutationID)`. Этот локальный grant выдаётся Source execution principal, а не автоматически processor principal.

Текущий approval-контракт автономного Scale требует одного подтверждения от reviewer, отличного от initiating processor principal. Processor не может подтверждать собственный Plan. Используйте существующий Plan approval workflow; пока approval не записан, receipt handoff остаётся незавершённым и Kubernetes dispatch не выполняется.

**Эти полномочия не взаимозаменяемы:** processing Grant разрешает только обработку receipt; Source Action Grant разрешает конкретное Kubron Action; локальный `operate` — полномочие внутри Kubron. Ни одно из них не доказывает Kubernetes RBAC. Перед мутацией Scale отдельно обращается к Kubernetes Authorization API и выполняет типизированный preflight. Отказ, недоступность или неполный ответ Authorization API приводят к fail-closed.

### Настройка переменной окружения

Установите `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` в точный ID, возвращённый при создании processor. Переменная должна присутствовать в окружении, унаследованном Kubron. После изменения полностью закройте и перезапустите Desktop.

Пример PowerShell для запуска из той же оболочки:

```powershell
$env:KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID = "<returned-principal-id>"
Start-Process "<path-to-Kubron.exe>"
```

Пример Linux/macOS:

```sh
export KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID="<returned-principal-id>"
kubron
```

Экспорт в оболочке действует только для приложений, запущенных из этой оболочки. Если Kubron запускается из меню Пуск, Dock или ярлыка рабочего стола, настройте пользовательское/системное окружение до запуска оттуда. Уже работающий процесс не перечитывает переменные окружения.

### Проверка и диагностика отказов

При старте Kubron разрешает указанный ID как ServicePrincipal локальной Organization `local` и проверяет, что principal активен, принадлежит Organization, имеет revision и подтверждён успешным результатом Critical Audit. Если principal отсутствует, имеет некорректный ID, неизвестен, приостановлен или отозван, Trigger worker не будет создан. В логах процесса появится предупреждение **“Desktop Trigger processing is disabled; trusted processor composition is unavailable”**; отдельного индикатора состояния processor внутри приложения пока нет.

Processing Grant и grants на выполнение перепроверяются на соответствующих durable boundaries. Истёкший или отозванный processing Grant блокирует handoff receipt → Plan/Run; истёкший или отозванный локальный `operate` блокирует выполнение действия. Fallback на интерактивного пользователя или разрешающий fallback отсутствует. Для повторной проверки grants перезапуск не нужен, но после изменения переменной окружения перезапуск обязателен.

Для отзыва используйте `RevokeDesktopTriggerProcessorPrincipal`, `RevokeDesktopTriggerProcessingGrant` и `RevokeDesktopLocalPermissionGrant`, передавая точный ID ресурса, текущую expected revision и уникальный mutation ID. Source Action Grant и его credential binding также нужно отозвать через соответствующий механизм управления авторизацией/credentials. Не заменяйте отозванные полномочия фиктивными ID.

### Жизненный цикл процесса и пользовательской сессии

Trigger worker принадлежит процессу Desktop. Сворачивание окна или блокировка операционной системы сами по себе не останавливают процесс. При закрытии Kubron запускается shutdown: Trigger worker отменяется, а Kubron дожидается завершения выполняющейся receipt-операции перед закрытием File-хранилищ. При принудительном завершении процесса receipt в состоянии processing остаётся durable; после истечения lease следующий запуск может забрать его и прочитать те же idempotency keys Plan/Run.

Границы crash/reopen гарантии важны: автоматический crash-тест имитирует сбой worker после durable-создания Plan и Run, но до завершения receipt; затем File-граф закрывается и открывается заново, после чего проверяется восстановление того же handoff. Это не буквальное убийство OS-процесса и не моделирование сбоя после Kubernetes-запроса. Неопределённый результат внешнего исполнения обрабатывается через reconciliation/Unknown в Run Engine и не должен приводить к слепому повтору side effect.

Автоматический выход Kubron по бездействию меняет интерактивную пользовательскую сессию. Блокировка экрана ОС и выход из учётной записи Kubron — разные события; не следует считать, что выход из Kubron эквивалентен сохранению неизменного аутентифицированного execution context. Проверьте желаемую политику workstation/session при ручной приёмке.
