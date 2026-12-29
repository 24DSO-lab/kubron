// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Эти тесты — страховка от главной ошибки ролевой модели: добавить новый Wails-метод и забыть
// его защитить. Они разбирают исходники internal/app/*.go и проверяют, что
//   - каждый экспортируемый метод App начинается с проверки права a.authz(...);
//   - изменяющие методы не защищены «слабым» правом чтения;
//   - особые методы (терминал, секреты, кластеры, пользователи) требуют именно своих прав.

// Методы без authz: до входа в систему они обязаны быть доступны.
var publicMethods = map[string]bool{
	"AuthStatus":     true,
	"SetupAdmin":     true,
	"Login":          true,
	"LoginSSO":       true,
	"CancelSSOLogin": true,
	"Logout":         true,
	"CurrentUser":    true,
	"ChangePassword": true,
	"ReportActivity": true,
	// Возможности оболочки нужны экрану входа, до сессии.
	"GetCapabilities": true,
}

// Точные требования для особых методов.
var exactPermission = map[string]Permission{
	// CreateRun performs runtime-specific owner authorization after resolving the Plan.
	"CreateRun":                      PermOperate,
	"CreateDesktopSchedule":          PermOperate,
	"ListDesktopSchedules":           PermRead,
	"ListDesktopScheduleOccurrences": PermRead,
	"SetDesktopScheduleEnabled":      PermOperate,
	"DeleteDesktopSchedule":          PermWrite,
	// Desktop Plan lifecycle: mutation requires operate; immutable reads require read.
	"CreatePlanDraft":      PermOperate,
	"UpdatePlanDraft":      PermOperate,
	"CommitPlanDraft":      PermOperate,
	"GetPlan":              PermRead,
	"GetPlanDraft":         PermRead,
	"AppendPlanApproval":   PermOperate,
	"GetPlanApprovalState": PermRead,
	// Baseline конфигурации (ADR-0027): просмотр и запуск проверки — read, изменение — baseline.manage.
	"BaselineKinds":           PermRead,
	"BaselineList":            PermRead,
	"BaselinePreviewNew":      PermBaselineManage,
	"BaselineCreate":          PermBaselineManage,
	"BaselineVersions":        PermRead,
	"BaselinePreviewVersion":  PermBaselineManage,
	"BaselineAddVersion":      PermBaselineManage,
	"BaselineSetActive":       PermBaselineManage,
	"BaselineExceptions":      PermRead,
	"BaselineAddException":    PermBaselineManage,
	"BaselineRemoveException": PermBaselineManage,
	"BaselineDelete":          PermBaselineManage,
	"DriftCheck":              PermRead,
	"DriftResults":            PermRead,
	"DriftResult":             PermRead,
	"AddHelmRepo":             PermClusterManage,
	"RemoveHelmRepo":          PermClusterManage,
	"UpdateHelmRepos":         PermClusterManage,
	"ListHelmRepos":           PermRead,
	"SearchHelmCharts":        PermRead,
	"GetHelmChartVersions":    PermRead,
	"GetHelmChartPackage":     PermRead,
	"PreviewHelmInstall":      PermWrite,
	"InstallHelmChart":        PermWrite,
	"PreviewHelmChartUpgrade": PermSecretsRead,
	"GetHelmUpgradeSources":   PermRead,
	"UpgradeHelmChart":        PermWrite,
	"PreviewHelmUpgrade":      PermSecretsRead,
	"UpgradeHelmRelease":      PermWrite,
	"RollbackHelmRelease":     PermOperate,
	"UninstallHelmRelease":    PermWrite,
	"GetHelmRevisionDiff":     PermSecretsRead,
	"GetSecretValue":          PermSecretsRead,
	"DetectShell":             PermExec,
	"StartTerminalSession":    PermExec,
	"WriteTerminal":           PermExec,
	"GetCertificateExpiry":    PermSecretsRead,
	"ResizeTerminal":          PermExec,
	"CloseTerminal":           PermExec,
	"StartPortForward":        PermPortForward,
	"StartServicePortForward": PermPortForward,
	"StopPortForward":         PermPortForward,
	"GetPortForwardURL":       PermPortForward,
	"PickKubeconfigFile":      PermClusterManage,
	// Organization-owned creation requires users.manage; the Team-owned branch remains team-scoped clusters.manage.
	"AddClusterFromFile":      PermUsersManage,
	"AddClusterFromText":      PermUsersManage,
	"UpdateCluster":           PermClusterManage,
	"InspectKubeconfig":       PermClusterManage,
	"TestKubeconfig":          PermClusterManage,
	"GetClusterKubeconfig":    PermClusterManage,
	"DeleteCluster":           PermClusterManage,
	"ListRoles":               PermUsersManage,
	"ListUsers":               PermUsersManage,
	"CreateUser":              PermUsersManage,
	"UpdateUserRole":          PermUsersManage,
	"SetUserDisabled":         PermUsersManage,
	"ResetUserPassword":       PermUsersManage,
	"DeleteUser":              PermUsersManage,
	"ApplyYAML":               PermWrite,
	"CreateResourceYAML":      PermWrite,
	"ScaleDeployment":         PermOperate,
	"RestartDeployment":       PermOperate,
	"RollbackDeployment":      PermOperate,
	"ScaleStatefulSet":        PermOperate,
	"RestartStatefulSet":      PermOperate,
	"ScaleReplicaSet":         PermOperate,
	"RestartDaemonSet":        PermOperate,
	"RetryJob":                PermOperate,
	"GetAuditLog":             PermAuditRead,
	"ExportAuditLog":          PermAuditRead,
	"SetIdleTimeout":          PermUsersManage,
	"CordonNode":              PermOperate,
	"DrainNode":               PermWrite,
	"StartNodeShell":          PermNodeShell,
	"StartDebugContainer":     PermDebug,
	"GetDebugOptions":         PermDebug,
	"SetDefaultIngressClass":  PermWrite,
	"SyncArgoApplication":     PermOperate,
	"RefreshArgoApplication":  PermOperate,
	"TerminateArgoOperation":  PermOperate,
	"RollbackArgoApplication": PermOperate,
	"OpenArgoUI":              PermPortForward,
	"SetArgoAPIToken":         PermClusterManage,
	"GenerateArgoAPIToken":    PermClusterManage,
	"DeleteArgoAPIToken":      PermWrite,
	"GetArgoApplicationDiff":  PermPortForward,
	"SuspendArgoAutoSync":     PermWrite,
	"ResumeArgoAutoSync":      PermWrite,
	"DeleteArgoApplication":   PermWrite,
	"GetFluxStatus":           PermRead,
	"GetFluxKustomizations":   PermRead,
	"GetFluxHelmReleases":     PermRead,
	"GetFluxSources":          PermRead,
	"GetFluxNotifications":    PermRead,
	"GetFluxImageAutomation":  PermRead,
	"GetFluxGraph":            PermRead,
	"ReconcileFlux":           PermOperate,
	"SuspendFlux":             PermWrite,
	"ResumeFlux":              PermWrite,
	"DeleteFlux":              PermWrite,
	"StartLogStream":          PermRead,
	"StopLogStream":           PermRead,
	"GetHelmReleaseContent":   PermSecretsRead,
	"CancelHelmOperation":     PermWrite,
	"ListHelmOperations":      PermRead,
	"GetHelmOperation":        PermRead,
	"ClearHelmOperations":     PermClusterManage,
	"AddHelmOCIRepo":          PermClusterManage,
	"AddHelmOCIChart":         PermClusterManage,
	"RemoveHelmOCIChart":      PermClusterManage,
	// Команды (этап 3): состав — администратор команды или организации (users.manage), кластеры — clusters.manage.
	"ListTeams":                 PermRead,
	"CreateTeam":                PermUsersManage,
	"RenameTeam":                PermUsersManage,
	"DeleteTeam":                PermUsersManage,
	"ListTeamMembers":           PermUsersManage,
	"SetTeamMember":             PermUsersManage,
	"RemoveTeamMember":          PermUsersManage,
	"AddClusterToTeam":          PermClusterManage,
	"AddInClusterToTeam":        PermClusterManage,
	"ResetClusterSharedAccount": PermClusterManage,
	"MoveCluster":               PermClusterManage,
	// Вход в кластер (ADR-0018): личные данные пользователя, права кластера проверяет Broker и authzCluster.
	"ConnectCluster":         PermRead,
	"AnswerChallenge":        PermRead,
	"PollChallenge":          PermRead,
	"CancelChallenge":        PermRead,
	"ListMyConnections":      PermRead,
	"DisconnectCluster":      PermRead,
	"IncidentOpen":           PermRead,
	"IncidentRefresh":        PermRead,
	"IncidentGet":            PermRead,
	"IncidentList":           PermRead,
	"IncidentMarkOutcome":    PermRead,
	"IncidentSaveFragment":   PermRead,
	"IncidentDeleteFragment": PermDiagnosticsLogs,
	"IncidentSetLogCapture":  PermRead,
	"IncidentReadFragment":   PermRead,
	"IncidentExport":         PermRead,
	"IncidentDelete":         PermDiagnosticsLogs,
	"IncidentGetSettings":    PermRead,
	"IncidentSaveSettings":   PermUsersManage,

	// Проблемы и статистика правил (ADR-0033, ADR-0034): просмотр — read, состав проблем — operate (как действия
	// над рабочими нагрузками), выгрузка статистики для мантейнеров — как настройки хранения (users.manage).
	"IncidentProblemList":     PermRead,
	"IncidentProblemGet":      PermRead,
	"IncidentProblemAttach":   PermOperate,
	"IncidentProblemDetach":   PermOperate,
	"IncidentProblemMerge":    PermOperate,
	"IncidentProblemCreate":   PermOperate,
	"IncidentRuleStats":       PermRead,
	"IncidentRuleStatsExport": PermUsersManage,

	// Upgrade Readiness (ADR-0025): только чтение, ничего в кластере не меняется.
	"ReadinessInfo":    PermRead,
	"ReadinessRun":     PermRead,
	"ReadinessHistory": PermRead,
	"ReadinessGet":     PermRead,
	"ReadinessCompare": PermRead,
	"ReadinessExport":  PermRead,
	// Technical identity administration uses a session-scoped owner check after this coarse permission gate.
	"ListTechnicalIdentityOwnerScopes":         PermClusterManage,
	"ListTechnicalIdentities":                  PermClusterManage,
	"GetTechnicalIdentity":                     PermClusterManage,
	"CreateTechnicalIdentity":                  PermClusterManage,
	"UpdateTechnicalIdentityDisplayName":       PermClusterManage,
	"SuspendTechnicalIdentity":                 PermClusterManage,
	"ResumeTechnicalIdentity":                  PermClusterManage,
	"RevokeTechnicalIdentity":                  PermClusterManage,
	"ListTechnicalIdentityBindings":            PermClusterManage,
	"AssignTechnicalIdentityCredentialBinding": PermClusterManage,
	"RevokeTechnicalIdentityCredentialBinding": PermClusterManage,
	// Grant and delegation methods require a Team or Organization admin gate; service authorizers narrow the owner scope.
	"ListTechnicalIdentityGrants":        PermClusterManage,
	"CreateTechnicalIdentityGrant":       PermClusterManage,
	"UpdateTechnicalIdentityGrant":       PermClusterManage,
	"RevokeTechnicalIdentityGrant":       PermClusterManage,
	"ListTechnicalIdentityDelegations":   PermClusterManage,
	"CreateTechnicalIdentityDelegation":  PermClusterManage,
	"UpdateTechnicalIdentityDelegation":  PermClusterManage,
	"SuspendTechnicalIdentityDelegation": PermClusterManage,
	"ResumeTechnicalIdentityDelegation":  PermClusterManage,
	"RevokeTechnicalIdentityDelegation":  PermClusterManage,
}

// Глаголы, по которым метод считается изменяющим: слабое право чтения для них недопустимо.
var mutatingPrefixes = []string{
	"Delete", "Scale", "Restart", "Rollback", "Retry", "Evict", "Apply",
	"Install", "Uninstall", "Add", "Update", "Create", "Reset", "Start", "Stop",
	"Exec", "Write", "Resize", "Close",

	"Cordon", "Drain",
	"Sync", "Refresh", "Terminate", "Generate",
	"Suspend", "Resume",
	"Set", "Remove", "Move", "Rename",
}

// Изменяющие по имени методы, которым чтения достаточно (с обоснованием).
var mutatingButReadOK = map[string]string{}

var permByIdent = map[string]Permission{
	"PermRead":          PermRead,
	"PermSecretsRead":   PermSecretsRead,
	"PermOperate":       PermOperate,
	"PermWrite":         PermWrite,
	"PermExec":          PermExec,
	"PermNodeShell":     PermNodeShell,
	"PermDebug":         PermDebug,
	"PermPortForward":   PermPortForward,
	"PermClusterManage": PermClusterManage,
	"PermUsersManage":   PermUsersManage,
	"PermAuditRead":     PermAuditRead,

	"PermDiagnosticsLogs": PermDiagnosticsLogs,
	"PermBaselineManage":  PermBaselineManage,
}

type methodGuard struct {
	name   string
	perm   Permission
	has    bool
	scoped bool
}

func parseAppMethods(t *testing.T) []methodGuard {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "app", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("internal/app/*.go files not found: %v", err)
	}
	fset := token.NewFileSet()
	var out []methodGuard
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
			if !ok || fn.Recv == nil || !fn.Name.IsExported() || !isAppReceiver(fn.Recv) {
				continue
			}
			g := methodGuard{name: fn.Name.Name}
			if fn.Body != nil && len(fn.Body.List) > 0 {
				g.perm, g.has = firstStmtPermission(fn.Body.List[0], t, fn.Name.Name)
				g.scoped = firstStmtScopedGuard(fn.Body.List[0])
			}
			out = append(out, g)
		}
	}
	return out
}

func isAppReceiver(r *ast.FieldList) bool {
	if len(r.List) != 1 {
		return false
	}
	typ := r.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	id, ok := typ.(*ast.Ident)
	return ok && id.Name == "App"
}

// firstStmtScopedGuard recognizes App methods whose first operation delegates to a narrowly scoped
// authorization context. The helper implementations are separately pinned by
// TestScopedAuthorizationHelpersAreBackedByOwnerOrSessionChecks.
func firstStmtScopedGuard(stmt ast.Stmt) bool {
	var nodes []ast.Node
	switch first := stmt.(type) {
	case *ast.AssignStmt:
		for _, expr := range first.Rhs {
			nodes = append(nodes, expr)
		}
	case *ast.ReturnStmt:
		for _, expr := range first.Results {
			nodes = append(nodes, expr)
		}
	default:
		return false
	}
	allowed := map[string]bool{
		"autonomyAdminCall": true, "autonomousTargetContext": true,
		"autonomousRunReader": true, "webTriggerSourceDependencies": true,
		"SetWebTriggerSourceState": true, "SetWebTriggerSource": true,
	}
	for _, node := range nodes {
		found := false
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !allowed[sel.Sel.Name] {
				return true
			}
			if receiver, ok := sel.X.(*ast.Ident); ok && receiver.Name == "a" {
				found = true
				return false
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

// firstStmtPermission ищет в первом операторе вызов a.authz(auth.PermX[, ключи и значения для журнала]).
func firstStmtPermission(stmt ast.Stmt, t *testing.T, method string) (Permission, bool) {
	ifs, ok := stmt.(*ast.IfStmt)
	if !ok {
		return "", false
	}
	var found Permission
	var has bool
	check := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "authz" && sel.Sel.Name != "authzCluster" && sel.Sel.Name != "authzTeam" && sel.Sel.Name != "authzAny") || len(call.Args) < 1 {
				return true
			}
			arg, ok := call.Args[0].(*ast.SelectorExpr)
			if !ok {
				t.Errorf("%s: the authz argument must be an auth.Perm* constant", method)
				return true
			}
			p, known := permByIdent[arg.Sel.Name]
			if !known {
				t.Errorf("%s: unknown permission %s (add it to the test's permByIdent)", method, arg.Sel.Name)
				return true
			}
			found, has = p, true
			return false
		})
	}
	if ifs.Init != nil {
		check(ifs.Init)
	}
	check(ifs.Cond)
	// Web Plan methods intentionally skip the session's active-cluster authz;
	// their first-statement guard still contains the Desktop-only authz branch.
	check(ifs.Body)
	return found, has
}


// Scoped Web APIs use owner/session-aware services instead of the active-cluster permission gate.
// Keep these exact authorization dependencies visible in source so a helper cannot silently become a bypass.
func TestScopedAuthorizationHelpersAreBackedByOwnerOrSessionChecks(t *testing.T) {
	required := map[string][]string{
		"autonomyAdminCall":             {"authorizeAutonomyOwner"},
		"autonomousTargetContext":       {"Current", "targetService"},
		"autonomousRunReader":           {"ResolveOwnerAndAuthorizePlan"},
		"webTriggerSourceDependencies":  {"Current", "Check", "postgresStore"},
	}
	files, err := filepath.Glob(filepath.Join("..", "app", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("internal/app/*.go files not found: %v", err)
	}
	found := make(map[string]map[string]bool, len(required))
	for _, path := range files {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			wants, ok := required[fn.Name.Name]
			if !ok {
				continue
			}
			seen := make(map[string]bool, len(wants))
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					seen[sel.Sel.Name] = true
				}
				return true
			})
			found[fn.Name.Name] = seen
		}
	}
	for helper, selectors := range required {
		seen, ok := found[helper]
		if !ok {
			t.Errorf("scoped authorization helper %s is missing", helper)
			continue
		}
		for _, selector := range selectors {
			if !seen[selector] {
				t.Errorf("%s no longer contains required authorization dependency %s", helper, selector)
			}
		}
	}
}

func TestEveryAppMethodIsGuarded(t *testing.T) {
	methods := parseAppMethods(t)
	if len(methods) < 100 {
		t.Fatalf("suspiciously few App methods: %d (is the parser broken?)", len(methods))
	}
	for _, m := range methods {
		if publicMethods[m.name] {
			if m.has {
				t.Errorf("%s: a public method must not call authz", m.name)
			}
			continue
		}
		if !m.has && !m.scoped {
			t.Errorf("%s: no permission check or scoped authorization context as the first statement", m.name)
		}
	}
}

func TestMethodPermissionsMatchPolicy(t *testing.T) {
	for _, m := range parseAppMethods(t) {
		if publicMethods[m.name] || !m.has || m.scoped {
			continue
		}
		if want, ok := exactPermission[m.name]; ok {
			if m.perm != want {
				t.Errorf("%s: requires %q, expected %q", m.name, m.perm, want)
			}
			continue
		}
		if _, ok := mutatingButReadOK[m.name]; ok {
			continue
		}
		weak := m.perm == PermRead || m.perm == PermSecretsRead
		if !weak {
			continue
		}
		for _, p := range mutatingPrefixes {
			if strings.HasPrefix(m.name, p) {
				t.Errorf("%s: the name looks like a mutating operation but is protected by %q; "+
					"use PermWrite (or add the method to exactPermission / mutatingButReadOK)", m.name, m.perm)
				break
			}
		}
	}
}

// Удаление, выселение и произвольный YAML — только с PermWrite (или более строгим): право operate,
// выданное оператору, не должно «просочиться» в разрушительные методы.
func TestDestructiveMethodsRequireWrite(t *testing.T) {
	for _, m := range parseAppMethods(t) {
		if !m.has || m.scoped {
			continue
		}

		destructive := strings.HasPrefix(m.name, "Delete") || strings.HasPrefix(m.name, "Evict") || strings.HasPrefix(m.name, "Drain") || m.name == "ApplyYAML" || m.name == "CreateResourceYAML"
		if !destructive || m.name == "DeleteCluster" || m.name == "DeleteUser" || m.name == "DeleteTeam" {
			continue // у этих особые права из exactPermission
		}
		if m.perm != PermWrite {
			t.Errorf("%s: a destructive method requires %q, expected %q", m.name, m.perm, PermWrite)
		}
	}
}

func TestExactPermissionTableHasNoStaleEntries(t *testing.T) {
	have := map[string]bool{}
	for _, m := range parseAppMethods(t) {
		have[m.name] = true
	}
	var stale []string
	for name := range exactPermission {
		if !have[name] {
			stale = append(stale, name)
		}
	}
	for name := range publicMethods {
		if !have[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("the test tables contain methods that do not exist in App: %v", stale)
	}
}

func TestPermIdentTableCoversAllPermissions(t *testing.T) {
	covered := map[Permission]bool{}
	for _, p := range permByIdent {
		covered[p] = true
	}
	for _, p := range allPermissions {
		if !covered[p] {
			t.Errorf("permission %q is missing from the test's permByIdent", p)
		}
	}
}
