// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/opsplatform"
	"github.com/24DSO-lab/kubron/internal/target"
)

// targetClusterReader — реализация target.ClusterReader (ADR-0055) поверх платформенного пути чтения.
//
// Это не новый путь к кластеру: каждое чтение — обычная операция платформы (beginOp → opsplatform.Provider.Begin),
// а значит проходит те же проверки, что и остальные модули: право auth.PermRead, принадлежность кластера команде
// и tenant.Scope из каталога, allowlist видов (Secret не читается ни при каких параметрах), лимитер, подключение
// через Manager.ConnectionFor (Broker/PlanFor/ConfigFor — единственное место построения rest.Config) и аудит
// операции. Адаптер сам не создаёт Kubernetes-клиентов и не читает kubeconfig.
//
// Дополнительно адаптер:
//   - принимает только requester'а-пользователя и только того, чья сессия владеет операцией (Op.Initiator):
//     чужой requester в запросе не позволяет читать «от чужого имени»;
//   - наружу отдаёт только идентичность объекта (kind, namespace, name, UID, resourceVersion) — ни spec, ни
//     data, ни аннотаций (ObservedObject не имеет для них полей);
//   - не раскрывает существование недоступного: отказ платформы (право, кластер не найден, вид вне allowlist)
//     — ErrForbidden, а сбой источника, таймаут и отмена — ErrUnavailable, не «пусто».
type targetClusterReader struct {
	begin       func(req opsplatform.OpRequest) (context.Context, *opsplatform.Op, error)
	currentUser func() (*auth.UserInfo, error)
}

var _ target.ClusterReader = targetClusterReader{}

// newTargetClusterReader возвращает target.ClusterReader поверх платформы вида App.
func newTargetClusterReader(a *App) target.ClusterReader {
	if a == nil {
		return targetClusterReader{}
	}
	return targetClusterReader{
		begin: a.beginOp,
		currentUser: func() (*auth.UserInfo, error) {
			if a.auth == nil {
				return nil, auth.ErrNotAuthenticated
			}
			return a.auth.Current()
		},
	}
}

const (
	targetReadModule = "target"
	targetReadGet    = "observe-get"
	targetReadList   = "observe-list"
)

func (r targetClusterReader) open(ctx context.Context, requester target.Actor, op, clusterID string) (context.Context, *opsplatform.Op, context.CancelFunc, error) {
	if ctx.Err() != nil {
		return nil, nil, nil, target.ErrUnavailable
	}
	if requester.Kind != target.ActorUser || requester.ID == "" || r.begin == nil {
		return nil, nil, nil, target.ErrForbidden
	}
	opCtx, o, err := r.begin(opsplatform.OpRequest{Module: targetReadModule, Operation: op, ClusterID: clusterID, Permission: auth.PermRead})
	if err != nil {
		if errors.Is(err, opsplatform.ErrUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, nil, target.ErrUnavailable
		}
		return nil, nil, nil, target.ErrForbidden // нет права, неизвестный/чужой кластер — неразличимо
	}
	if r.currentUser == nil {
		o.End(target.ErrForbidden)
		return nil, nil, nil, target.ErrForbidden
	}
	user, userErr := r.currentUser()
	if userErr != nil || user == nil || user.ID != requester.ID || user.Disabled || user.MustChangePassword ||
		o.Initiator != user.Username {
		o.End(target.ErrForbidden)
		return nil, nil, nil, target.ErrForbidden
	}
	// Контекст операции несёт её срок и сессию; отмена вызывающего должна прерывать чтение тоже.
	cctx, cancel := context.WithCancel(opCtx)
	stop := context.AfterFunc(ctx, cancel)
	return cctx, o, func() { stop(); cancel() }, nil
}

// mapTargetReadErr переводит ошибки платформы в контракт target.ClusterReader.
func mapTargetReadErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, opsplatform.ErrNotFound):
		return target.ErrNotFound
	case errors.Is(err, opsplatform.ErrForbidden):
		return target.ErrForbidden
	default: // ErrUnavailable, ErrTooLarge, отмена и всё неизвестное — источник недоступен, а не «пусто»
		return target.ErrUnavailable
	}
}

// GetObject реализует target.ClusterReader.
func (r targetClusterReader) GetObject(ctx context.Context, req target.GetObjectRequest) (target.ObservedObject, error) {
	cctx, o, done, err := r.open(ctx, req.Requester, targetReadGet, req.Ref.ClusterID)
	if err != nil {
		return target.ObservedObject{}, err
	}
	defer done()
	gvk := schema.GroupVersionKind{Group: req.Ref.Group, Version: req.Ref.Version, Kind: req.Ref.Kind}
	obj, err := o.Reader.Get(cctx, gvk, req.Ref.Namespace, req.Ref.Name)
	if err != nil {
		o.End(err)
		return target.ObservedObject{}, mapTargetReadErr(err)
	}
	result := observed(cctx, o.Reader, req.Ref.ClusterID, gvk, obj)
	if result.OwnerChain == nil {
		o.End(nil, "owner-chain")
	} else {
		o.End(nil)
	}
	return result, nil
}

func observed(ctx context.Context, reader opsplatform.Reader, clusterID string, gvk schema.GroupVersionKind, obj *unstructured.Unstructured) target.ObservedObject {
	return target.ObservedObject{
		Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind,
		Resource: resourceForObserved(gvk), Namespace: obj.GetNamespace(), Name: obj.GetName(),
		UID: string(obj.GetUID()), ResourceVersion: obj.GetResourceVersion(),
		OwnerChain: resolveOwnerChain(ctx, reader, clusterID, obj),
	}
}

// resourceForObserved uses the platform's explicit GVK-to-resource allowlist.
func resourceForObserved(gvk schema.GroupVersionKind) string {
	resource, _, ok := opsplatform.ResourceFor(gvk)
	if !ok {
		return ""
	}
	return resource
}

// resolveOwnerChain follows only an unambiguous Kubernetes controller-owner chain.
// Any missing, inaccessible, cyclic, or ambiguous link yields no chain; it never guesses by Kind or name.
func resolveOwnerChain(ctx context.Context, reader opsplatform.Reader, clusterID string, child *unstructured.Unstructured) []target.TargetIdentity {
	const maxOwnerDepth = 8
	if reader == nil || child == nil {
		return nil
	}
	current := child
	seen := map[string]bool{string(child.GetUID()): true}
	chain := make([]target.TargetIdentity, 0, maxOwnerDepth)
	for depth := 0; depth < maxOwnerDepth; depth++ {
		refs := current.GetOwnerReferences()
		if len(refs) == 0 {
			return chain
		}
		var selected *metav1.OwnerReference
		controllers := 0
		for i := range refs {
			if refs[i].Controller != nil && *refs[i].Controller {
				selected = &refs[i]
				controllers++
			}
		}
		if controllers != 1 || selected == nil {
			return nil
		}
		if selected.UID == "" || seen[string(selected.UID)] {
			return nil
		}
		gv, err := schema.ParseGroupVersion(selected.APIVersion)
		if err != nil || selected.Kind == "" || selected.Name == "" {
			return nil
		}
		gvk := gv.WithKind(selected.Kind)
		resource, namespaced, ok := opsplatform.ResourceFor(gvk)
		if !ok {
			return nil
		}
		ns := ""
		if namespaced {
			ns = current.GetNamespace()
		}
		parent, err := reader.Get(ctx, gvk, ns, selected.Name)
		if err != nil || parent == nil || string(parent.GetUID()) != string(selected.UID) ||
			parent.GetName() != selected.Name || parent.GetNamespace() != ns {
			return nil
		}
		identity := target.TargetIdentity{
			ClusterID: clusterID, Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind,
			Resource: resource, Namespace: parent.GetNamespace(), Name: parent.GetName(), UID: string(parent.GetUID()),
		}
		chain = append(chain, identity)
		seen[string(parent.GetUID())] = true
		current = parent
	}
	// A chain that exceeds the hard bound is incomplete.
	if len(current.GetOwnerReferences()) != 0 {
		return nil
	}
	return chain
}

// ListObjects реализует target.ClusterReader: не больше Limit объектов, Truncated при превышении.
func (r targetClusterReader) ListObjects(ctx context.Context, req target.ListObjectsRequest) (target.ListObjectsResult, error) {
	if req.Limit < 1 {
		return target.ListObjectsResult{}, target.ErrForbidden
	}
	label, err := labelSelectorString(req.Labels)
	if err != nil {
		return target.ListObjectsResult{}, target.ErrForbidden
	}
	field, err := fieldSelectorString(req.Fields)
	if err != nil {
		return target.ListObjectsResult{}, target.ErrForbidden
	}
	cctx, o, done, err := r.open(ctx, req.Requester, targetReadList, req.ClusterID)
	if err != nil {
		return target.ListObjectsResult{}, err
	}
	defer done()

	gvk := schema.GroupVersionKind{Group: req.Group, Version: req.Version, Kind: req.Kind}
	namespaces := append([]string(nil), req.Namespaces...)
	if len(namespaces) == 0 {
		namespaces = []string{""} // все пространства имён
	}
	sort.Strings(namespaces)

	var (
		out               []target.ObservedObject
		truncated         bool
		readErr           error
		ownerChainPartial bool
	)
	seen := map[string]bool{}
	for _, ns := range namespaces {
		if seen[ns] {
			continue
		}
		seen[ns] = true
		// Limit+1 на пространство имён: этого достаточно, чтобы понять, что объектов больше Limit.
		res, err := o.Reader.List(cctx, gvk, opsplatform.ListOptions{Namespace: ns, LabelSelector: label, FieldSelector: field, Limit: int64(req.Limit) + 1})
		if err != nil {
			readErr = err
			break
		}
		truncated = truncated || res.Truncated
		for _, item := range res.Items {
			observedItem := observed(cctx, o.Reader, req.ClusterID, gvk, &item)
			if observedItem.OwnerChain == nil {
				ownerChainPartial = true
			}
			out = append(out, observedItem)
		}
	}
	if readErr != nil {
		o.End(readErr)
		return target.ListObjectsResult{}, mapTargetReadErr(readErr)
	}
	if ownerChainPartial {
		o.End(nil, "owner-chain")
	} else {
		o.End(nil)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > req.Limit {
		out, truncated = out[:req.Limit], true
	}
	return target.ListObjectsResult{Objects: out, Truncated: truncated}, nil
}

// labelSelectorString переводит декларативный селектор в строку через labels (никакой ручной склейки значений).
func labelSelectorString(s target.LabelSelector) (string, error) {
	sel := labels.NewSelector()
	keys := make([]string, 0, len(s.MatchLabels))
	for k := range s.MatchLabels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		req, err := labels.NewRequirement(k, selection.Equals, []string{s.MatchLabels[k]})
		if err != nil {
			return "", err
		}
		sel = sel.Add(*req)
	}
	for _, e := range s.MatchExpressions {
		var op selection.Operator
		switch e.Operator {
		case target.OpIn:
			op = selection.In
		case target.OpNotIn:
			op = selection.NotIn
		case target.OpExists:
			op = selection.Exists
		case target.OpDoesNotExist:
			op = selection.DoesNotExist
		default:
			return "", target.ErrInvalid
		}
		req, err := labels.NewRequirement(e.Key, op, e.Values)
		if err != nil {
			return "", err
		}
		sel = sel.Add(*req)
	}
	return sel.String(), nil
}

// fieldSelectorString — равенства по полям; допустимость поля проверяет домен (target.AllowedFields). Значение с
// управляющими символами селектора — отказ всего запроса: молча пропущенное требование расширило бы выборку.
func fieldSelectorString(fs []target.FieldRequirement) (string, error) {
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		if f.Field == "" || strings.ContainsAny(f.Field+f.Value, ",=!") {
			return "", target.ErrInvalid
		}
		parts = append(parts, f.Field+"="+f.Value)
	}
	sort.Strings(parts)
	return strings.Join(parts, ","), nil
}
