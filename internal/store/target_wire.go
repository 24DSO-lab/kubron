// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"sort"
	"sync"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo"
	"github.com/24DSO-lab/kubron/internal/store/filetarget"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// Сборка Phase 2 (ADR-0053, ADR-0054, ADR-0057, ADR-0058 Lane C): хранилища Target/Autonomy/Critical Audit,
// доверенный ownership resolver и Access. Интерфейс Store намеренно не расширяется: у него есть реализации и
// заглушки вне этого пакета, а Phase 2 подключается постепенно; фабрики ниже определяют реализацию по типу Store.

// autonomyRepos — три репозитория Autonomy одного хранилища и выборки текущих версий по owner'у (последние не
// входят в контракты Lane B, но нужны сервисному слою: evaluator получает уже выбранные агрегаты).
type autonomyRepos interface {
	autonomy.PolicyRepository
	autonomy.ProfileRepository
	autonomy.BindingRepository
	ListPolicies(ctx context.Context, owner autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Policy, error)
	ListProfiles(ctx context.Context, owner autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Profile, error)
	ListBindings(ctx context.Context, owner autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Binding, error)
	autonomy.BoundedReader
}

// Файловые хранилища — по одному экземпляру на каталог: их согласованность держится на мьютексе
// экземпляра, а два экземпляра на один каталог потеряли бы чужие записи.
var (
	fileMu       sync.Mutex
	fileTargets  = map[string]*filetarget.Backend{}
	fileAutonomy = map[string]*autonomyrepo.File{}
	fileCritical = map[string]*audit.FileCriticalRecorder{}
)

// phase2Dir возвращает каталог данных файловой реализации; ok=false — PostgreSQL.
func phase2Dir(st Store) (dir string, ok bool) {
	if wrapped, ok := st.(interface{ BaseStore() Store }); ok {
		return phase2Dir(wrapped.BaseStore())
	}
	switch s := st.(type) {
	case fileStore:
		return s.dir, true
	case extStore:
		return k8s.GetKubronDir(), true // как Readiness/Baselines: публичный pkg/ext этих данных не знает
	}
	return "", false
}

// OpenTargetBackend возвращает target.Backend хранилища: File — каталог target в каталоге данных, PostgreSQL —
// pgstore. Неизвестная реализация Store — target.ErrUnavailable (отказ, а не молчаливая подмена).
func OpenTargetBackend(st Store) (target.Backend, error) {
	if graphStore, ok := st.(interface{ Phase3Graph() *phase3file.Store }); ok {
		graph := graphStore.Phase3Graph()
		if graph == nil || graph.Target == nil || graph.Coord == nil {
			return nil, target.ErrUnavailable
		}
		return &revisionedTargetBackend{
			Backend: graph.Target,
			coord:   graph.Coord,
			owners:  NewTargetOwnership(st),
		}, nil
	}
	if p, ok := st.(pgBackend); ok {
		return p.s.TargetBackend(), nil
	}
	dir, ok := phase2Dir(st)
	if !ok {
		return nil, target.ErrUnavailable
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	dir = filepath.Join(dir, "target")
	if b, ok := fileTargets[dir]; ok {
		return b, nil
	}
	b, err := filetarget.Open(dir)
	if err != nil {
		return nil, err
	}
	fileTargets[dir] = b
	return b, nil
}

// openAutonomyRepos возвращает НЕаудируемые репозитории Autonomy хранилища (File — каталог autonomy, PostgreSQL — pgstore).
func openAutonomyRepos(st Store) (autonomyRepos, error) {
	if graphStore, ok := st.(interface{ Phase3Graph() *phase3file.Store }); ok {
		graph := graphStore.Phase3Graph()
		if graph == nil || graph.Autonomy == nil {
			return nil, autonomy.ErrUnavailable
		}
		return graph.Autonomy, nil
	}
	if p, ok := st.(pgBackend); ok {
		return p.s.AutonomyRepositories(), nil
	}
	dir, ok := phase2Dir(st)
	if !ok {
		return nil, autonomy.ErrUnavailable
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	dir = filepath.Join(dir, "autonomy")
	if r, ok := fileAutonomy[dir]; ok {
		return r, nil
	}
	r, err := autonomyrepo.OpenFile(dir)
	if err != nil {
		return nil, err
	}
	fileAutonomy[dir] = r
	return r, nil
}

// OpenCriticalRecorder возвращает журнал критичного аудита хранилища (File — каталог critical-audit, PostgreSQL —
// pgstore).
func OpenCriticalRecorder(st Store) (audit.CriticalRecorder, error) {
	if p, ok := st.(pgBackend); ok {
		return p.s.CriticalRecorder(), nil
	}
	dir, ok := phase2Dir(st)
	if !ok {
		return nil, audit.ErrCriticalDurability
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	dir = filepath.Join(dir, "critical-audit")
	if r, ok := fileCritical[dir]; ok {
		return r, nil
	}
	r, err := audit.OpenCriticalFile(dir)
	if err != nil {
		return nil, err
	}
	fileCritical[dir] = r
	return r, nil
}

// CloseCriticalRecorder releases the File-backed Critical Audit journal cached for st.
// PostgreSQL owns its recorder for the database lifetime, so this is a no-op there.
func CloseCriticalRecorder(st Store) error {
	if st == nil {
		return nil
	}
	if _, ok := st.(pgBackend); ok {
		return nil
	}
	dir, ok := phase2Dir(st)
	if !ok {
		return nil
	}
	dir = filepath.Join(dir, "critical-audit")
	fileMu.Lock()
	recorder := fileCritical[dir]
	delete(fileCritical, dir)
	fileMu.Unlock()
	if recorder == nil {
		return nil
	}
	return recorder.Close()
}

// storeDirectory и storeAccess — опциональные возможности PostgreSQL-хранилища (как в app_auth.go): у File/Desktop
// Team directory и auth.Access нет, и это штатное состояние локальной области, а не ошибка.
func storeDirectory(st Store) auth.Directory {
	if d, ok := st.(interface{ Directory() auth.Directory }); ok {
		return d.Directory()
	}
	return nil
}

func storeAccess(st Store) auth.Access {
	if a, ok := st.(interface{ Access() auth.Access }); ok {
		return a.Access()
	}
	return nil
}

// storeOrg возвращает организацию каталога: для PostgreSQL — pgstore.Store.OrgID(), для File/Desktop — пусто
// (локальная single-user область). Организация берётся из доверенного хранилища, а не из запроса.
func storeOrg(st Store) string {
	if p, ok := st.(pgBackend); ok {
		return p.s.OrgID()
	}
	return ""
}

// ---------- ownership resolver (ADR-0053) ----------

// clusterCatalog — то, что resolver читает у k8s.ClusterStore: только метаданные.
type clusterCatalog interface {
	Get(id string) (*k8s.ClusterMeta, error)
}

type targetOwnership struct {
	clusters clusterCatalog
	coord    interface {
		Held(context.Context) bool
		WithExclusive(context.Context, func(context.Context) error) error
	}
	orgID string         // "" — локальная область (File/Desktop)
	dir   auth.Directory // nil — нет Team directory
}

// NewTargetOwnership возвращает доверенный target.OwnershipResolver поверх существующего cluster catalog
// (Store.Clusters) и Directory. Нового каталога не создаёт; OrgID/TeamID из клиентских запросов не принимает.
func NewTargetOwnership(st Store) target.OwnershipResolver {
	r := targetOwnership{clusters: st.Clusters(), orgID: storeOrg(st), dir: storeDirectory(st)}
	if graphStore, ok := st.(interface{ Phase3Graph() *phase3file.Store }); ok {
		if graph := graphStore.Phase3Graph(); graph != nil {
			r.coord = graph.Coord
		}
	}
	return r
}

// ResolveClusterOwner реализует target.OwnershipResolver. Любая неполнота — отказ.
func (r targetOwnership) ResolveClusterOwner(ctx context.Context, clusterID string) (target.ClusterOwner, error) {
	if ctx.Err() != nil || r.clusters == nil {
		return target.ClusterOwner{}, target.ErrUnavailable
	}
	var meta *k8s.ClusterMeta
	readOwner := func(readCtx context.Context) error {
		if revisioned, ok := r.clusters.(interface {
			GetWithRevision(context.Context, string) (*k8s.ClusterMeta, error)
		}); ok {
			if r.coord == nil || !r.coord.Held(readCtx) {
				return target.ErrUnavailable
			}
			var readErr error
			meta, readErr = revisioned.GetWithRevision(readCtx, clusterID)
			return readErr
		}
		var readErr error
		meta, readErr = r.clusters.Get(clusterID)
		return readErr
	}
	var err error
	if r.coord != nil && !r.coord.Held(ctx) {
		err = r.coord.WithExclusive(ctx, readOwner)
	} else {
		err = readOwner(ctx)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, pgstore.ErrClusterNotFound):
		return target.ClusterOwner{}, target.ErrNotFound
	case err != nil || meta == nil || meta.ID != clusterID:
		return target.ClusterOwner{}, target.ErrUnavailable // недоступно либо каталог противоречив
	}

	if r.orgID == "" {
		// Локальная область: Team не поддерживается, непустой TeamID без доверенного Directory — не доказательство.
		if meta.TeamID != "" || r.dir != nil {
			return target.ClusterOwner{}, target.ErrUnavailable
		}
		return target.ClusterOwner{OrgID: target.LocalOrgID}, nil
	}

	owner := target.ClusterOwner{OrgID: r.orgID, TeamID: meta.TeamID}
	if meta.TeamID != "" {
		if r.dir == nil {
			return target.ClusterOwner{}, target.ErrUnavailable
		}
		teams, err := r.dir.Teams()
		if err != nil {
			return target.ClusterOwner{}, target.ErrUnavailable
		}
		known := false
		for _, t := range teams {
			if t.ID == meta.TeamID {
				known = true
				break
			}
		}
		if !known {
			return target.ClusterOwner{}, target.ErrUnavailable // Team не в Directory этой Organization: устаревший owner
		}
	}
	if _, err := owner.Scope(); err != nil {
		return target.ClusterOwner{}, target.ErrUnavailable
	}
	return owner, nil
}

// ---------- Access поверх app-RBAC (ADR-0041, ADR-0053) ----------

// LocalIdentity — сведения о единственном пользователе локальной области (File/Desktop), где нет auth.Access и
// действует глобальная роль пользователя. Значения вычисляются сервером, не клиентом.
type LocalIdentity struct {
	// CurrentUserID — id вошедшего пользователя; пусто — никого нет.
	CurrentUserID func() string
	// CanManageTargets — вправе ли вошедший пользователь управлять группами (глобальная роль имеет
	// auth.PermClusterManage).
	CanManageTargets func() bool
}

type targetAccess struct {
	orgID  string
	access auth.Access
	dir    auth.Directory
	local  LocalIdentity
}

// NewTargetAccess возвращает target.Access поверх существующего app-RBAC.
//
// Правила: управлять Organization-группой вправе администратор организации; Team-группой — участник этой Team с
// ролью, имеющей auth.PermClusterManage. Sharing и видимость права изменять не дают. Для неизвестной и чужой
// Organization/Team ответ одинаков (ErrForbidden). Видимы Team-группы своих Team и Organization-группы организации
// участникам и администраторам; Organization-ownership не открывает Team-группы (ADR-0053).
func NewTargetAccess(st Store, local LocalIdentity) target.Access {
	return targetAccess{orgID: storeOrg(st), access: storeAccess(st), dir: storeDirectory(st), local: local}
}

func (a targetAccess) user(actor target.Actor) (string, error) {
	if actor.Kind != target.ActorUser || actor.ID == "" {
		return "", target.ErrForbidden
	}
	return actor.ID, nil
}

// AuthorizeGroupAdmin реализует target.Access.
func (a targetAccess) AuthorizeGroupAdmin(ctx context.Context, actor target.Actor, owner target.OwnerScope, _ target.AdminAction) error {
	if ctx.Err() != nil {
		return target.ErrUnavailable
	}
	uid, err := a.user(actor)
	if err != nil {
		return err
	}
	return a.authorizeOwnerAdmin(uid, owner)
}

// authorizeOwnerAdmin — общее правило «кто вправе изменять объекты владельца»: им пользуются и Target Group, и
// Autonomy Policy/Profile/Binding (ADR-0053/0056/0057), чтобы модели авторизации не расходились. uid — уже
// проверенный идентификатор пользователя из серверной сессии. Ошибки — target.ErrForbidden/ErrUnavailable.
func (a targetAccess) authorizeOwnerAdmin(uid string, owner target.OwnerScope) error {
	if owner.Validate() != nil {
		return target.ErrForbidden
	}
	if a.orgID == "" { // локальная область
		if owner != target.OrganizationOwner(target.LocalOrgID) || a.local.CurrentUserID == nil || a.local.CanManageTargets == nil {
			return target.ErrForbidden
		}
		if a.local.CurrentUserID() != uid || !a.local.CanManageTargets() {
			return target.ErrForbidden
		}
		return nil
	}
	if a.access == nil || a.dir == nil {
		return target.ErrUnavailable // нет источника прав — fail closed
	}
	if owner.OrgID != a.orgID {
		return target.ErrForbidden
	}
	if owner.Kind == target.OwnerOrganization {
		if a.access.IsOrgAdmin(uid) {
			return nil
		}
		return target.ErrForbidden
	}
	teams, err := a.dir.Teams()
	if err != nil {
		return target.ErrUnavailable
	}
	known := false
	for _, t := range teams {
		if t.ID == owner.TeamID {
			known = true
			break
		}
	}
	if !known {
		return target.ErrForbidden
	}
	if role, ok := a.access.TeamRole(uid, owner.TeamID); ok && role.Has(auth.PermClusterManage) {
		return nil
	}
	return target.ErrForbidden
}

// ViewerFor реализует target.Access.
func (a targetAccess) ViewerFor(ctx context.Context, actor target.Actor) (target.Viewer, error) {
	if ctx.Err() != nil {
		return target.Viewer{}, target.ErrUnavailable
	}
	uid, err := a.user(actor)
	if err != nil {
		return target.Viewer{}, err
	}
	if a.orgID == "" {
		if a.local.CurrentUserID == nil || a.local.CurrentUserID() != uid {
			return target.Viewer{}, target.ErrForbidden
		}
		return target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}, nil
	}
	if a.access == nil || a.dir == nil {
		return target.Viewer{}, target.ErrUnavailable
	}
	teams, err := a.dir.Teams()
	if err != nil {
		return target.Viewer{}, target.ErrUnavailable
	}
	exists := make(map[string]bool, len(teams))
	for _, t := range teams {
		exists[t.ID] = true
	}
	var scopes []target.OwnerScope
	for teamID := range a.access.TeamRoles(uid) {
		if exists[teamID] { // членство в удалённой Team видимости не даёт
			scopes = append(scopes, target.TeamOwner(a.orgID, teamID))
		}
	}
	sort.Slice(scopes, func(i, j int) bool { return scopes[i].TeamID < scopes[j].TeamID })
	if len(scopes) > 0 || a.access.IsOrgAdmin(uid) {
		scopes = append([]target.OwnerScope{target.OrganizationOwner(a.orgID)}, scopes...)
	}
	return target.Viewer{Scopes: scopes}, nil
}
