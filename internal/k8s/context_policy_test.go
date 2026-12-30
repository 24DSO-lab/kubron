// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Запрос к кластеру, который начал метод вида (Manager), берёт родителя из m.baseCtx(): при Close (конец сессии)
// он обрывается, а не продолжает работать от имени закрытой сессии. Прямой context.Background() допустим только
// там, где у кода нет вида или операция намеренно переживает сессию. Такие места перечислены здесь с причиной;
// новое место, не внесённое в список, красит тест, а запись без места в коде считается устаревшей.
// Ключ: «файл:функция».
var backgroundAllowed = map[string]string{
	// Корни жизни: у контекста свой cancel, им владеет не вид.
	"client.go:baseCtx":             "запасной родитель, когда у вида нет отмены (десктоп, тесты)",
	"informers.go:newOverviewCache": "кэш общий для видов и живёт, пока живо подключение",
	"helm_cache.go:newHelmCache":    "кэш общий для видов и живёт, пока живо подключение",
	"crdcache.go:newCRDCache":       "кэш общий для видов и живёт, пока живо подключение",
	"crdcache.go:acquireCRDCache":   "кэш общий для видов: его запуск не привязан к виду, который случайно открыл его первым",
	"terminal.go:startTerminal":     "у терминала свой cancel; сессия закрывает его через реестр терминалов",
	"stream.go:StartLogStream":      "у потока логов свой cancel; сессия закрывает его через реестр потоков",

	// Нет вида: функция получает подключение или область Helm, а не Manager. Чтобы подвязать их к виду, нужно
	// менять сигнатуры вызывающих.
	"crd.go:customKindInfo":                    "нет Manager: получает только подключение",
	"cluster_settings.go:CheckKubeconfig":      "нет Manager: проверка kubeconfig до подключения",
	"helm_cache.go:helmCache":                  "метод подключения, общего для видов",
	"helm_cache_lazy.go:warm":                  "фоновый прогрев кэша Helm, общего для видов",
	"helm_oci.go:ociPackage":                   "нет Manager: область Helm (helmScope)",
	"helm_repo.go:updateOneHelmRepo":           "нет Manager: область Helm (helmScope)",
	"helm_repo.go:lookupHelmChartVersion":      "нет Manager: область Helm (helmScope)",
	"argocd_ui.go:openArgoProxy":               "PortForwardManager: у проброса свой жизненный цикл",
	"argocd_ui.go:openArgoLocal":               "PortForwardManager: у проброса свой жизненный цикл",
	"argocd_ui.go:argoClient":                  "PortForwardManager: у проброса свой жизненный цикл",
	"argocd_token_gen.go:GenerateArgoAPIToken": "PortForwardManager: у проброса свой жизненный цикл",
	"argocd_diff.go:GetArgoApplicationDiff":    "PortForwardManager: у проброса свой жизненный цикл",
	"portforward.go:startService":              "PortForwardManager: у проброса свой жизненный цикл",
	"portforward.go:startProxy":                "PortForwardManager: у проброса свой жизненный цикл",

	// Изменения кластера: прерывать ли их при конце сессии, решается отдельно (ни одно из решений не принято, поэтому
	// поведение прежнее). Rollback и uninstall неотменяемы намеренно: оборванный откат оставляет релиз в
	// промежуточном состоянии.
	"helm_install.go:InstallHelmChart":       "изменение кластера: решение о прерывании при конце сессии не принято",
	"helm_chart_upgrade.go:UpgradeHelmChart": "изменение кластера: решение о прерывании при конце сессии не принято",
	"helm_upgrade.go:UpgradeHelmRelease":     "изменение кластера: решение о прерывании при конце сессии не принято",
	"helm_actions.go:RollbackHelmRelease":    "неотменяемая операция: оборванный откат оставляет релиз в промежуточном состоянии",
	"helm_actions.go:UninstallHelmRelease":   "неотменяемая операция: оборванное удаление оставляет релиз в промежуточном состоянии",
	"node_actions.go:CordonNode":             "изменение кластера: решение о прерывании при конце сессии не принято",
	"node_actions.go:DrainNode":              "изменение кластера: решение о прерывании при конце сессии не принято",
	"node_actions.go:StartNodeShell":         "создаёт Pod: оборванный запуск оставил бы его без очистки",
	"node_actions.go:deleteNodeShellPod":     "очистка обязана пережить отменённую сессию",
	"helm_progress.go:collectDiagnostics":    "диагностика после таймаута готовности работает уже после отмены контекста операции",

	// ConfigFor не принимает контекст как параметр (публичная функция), но внутри нужно получить токен
	// у брокера. Контекст без отмены: операция кратковременная и не привязана к сессии вида.
	"configfor.go:ConfigFor":                 "получение токена клиентского сертификата внутри ConfigFor",
}

func TestBackgroundContextsAreAllowlisted(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files found: %v", err)
	}
	fset := token.NewFileSet()
	found := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", f, err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "context" || (sel.Sel.Name != "Background" && sel.Sel.Name != "TODO") {
					return true
				}
				found[f+":"+fn.Name.Name] = true
				return true
			})
		}
	}
	var unlisted, stale []string
	for key := range found {
		if _, ok := backgroundAllowed[key]; !ok {
			unlisted = append(unlisted, key)
		}
	}
	for key := range backgroundAllowed {
		if !found[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(unlisted)
	sort.Strings(stale)
	for _, key := range unlisted {
		t.Errorf("%s: context.Background()/TODO() outside the allowlist; derive the context from m.baseCtx() "+
			"(requests of a view end with the session) or add the place to backgroundAllowed with a reason", key)
	}
	for _, key := range stale {
		t.Errorf("%s: the allowlist entry has no context.Background() in the code any more; remove it", key)
	}
}
