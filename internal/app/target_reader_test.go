// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/opsplatform"
	"github.com/24DSO-lab/kubron/internal/target"
)

// fakeKubeReader — opsplatform.Reader с записью обращений.
type fakeKubeReader struct {
	objects   map[string]unstructured.Unstructured // "ns/name"
	getErr    error
	listErr   error
	truncated bool
	lastList  opsplatform.ListOptions
	lists     []opsplatform.ListOptions
	block     bool
}

func obj(ns, name, uid, rv string) unstructured.Unstructured {
	u := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"secretLookingField": "must-not-leak"},
		"data": map[string]any{"password": "must-not-leak"},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID(uid))
	u.SetResourceVersion(rv)
	u.SetAnnotations(map[string]string{"note": "must-not-leak"})
	return u
}

func (f *fakeKubeReader) Get(ctx context.Context, _ schema.GroupVersionKind, ns, name string) (*unstructured.Unstructured, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.getErr != nil {
		return nil, f.getErr
	}
	o, ok := f.objects[ns+"/"+name]
	if !ok {
		return nil, opsplatform.ErrNotFound
	}
	return &o, nil
}

func (f *fakeKubeReader) List(ctx context.Context, _ schema.GroupVersionKind, opts opsplatform.ListOptions) (*opsplatform.ListResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.lastList = opts
	f.lists = append(f.lists, opts)
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	var items []unstructured.Unstructured
	for _, o := range f.objects {
		if opts.Namespace == "" || o.GetNamespace() == opts.Namespace {
			items = append(items, o)
		}
	}
	if opts.Limit > 0 && int64(len(items)) > opts.Limit {
		items = items[:opts.Limit]
	}
	return &opsplatform.ListResult{Items: items, Truncated: f.truncated}, nil
}

func (*fakeKubeReader) PodLogs(context.Context, opsplatform.LogRequest) ([]byte, error) {
	return nil, errors.New("the target reader must never read logs")
}
func (*fakeKubeReader) ServerVersion(context.Context) (version.Info, error) {
	return version.Info{}, nil
}
func (*fakeKubeReader) ServerResources(context.Context) ([]*metav1.APIResourceList, error) {
	return nil, nil
}

// readerHarness собирает targetClusterReader поверх fake-платформы и считает вызовы End.
type readerHarness struct {
	reader   targetClusterReader
	kube     *fakeKubeReader
	requests []opsplatform.OpRequest
	ends     atomic.Int32
	endErrs  []error
	beginErr error
	user     string
}

func newHarness(kube *fakeKubeReader) *readerHarness {
	h := &readerHarness{kube: kube, user: "u1"}
	h.reader = targetClusterReader{
		currentUser: func() (*auth.UserInfo, error) {
			return &auth.UserInfo{ID: h.user, Username: h.user}, nil
		},
		begin: func(req opsplatform.OpRequest) (context.Context, *opsplatform.Op, error) {
			h.requests = append(h.requests, req)
			if h.beginErr != nil {
				return nil, nil, h.beginErr
			}
			opCtx, cancel := context.WithCancel(context.Background())
			op := opsplatform.NewOp(&opsplatform.Op{Initiator: h.user, Reader: kube, StartedAt: time.Now()}, opsplatform.Hooks{
				End: func(err error, _ ...string) { h.ends.Add(1); h.endErrs = append(h.endErrs, err); cancel() },
			})
			return opCtx, op, nil
		},
	}
	return h
}

var u1 = target.Actor{Kind: target.ActorUser, ID: "u1"}

func ref(ns, name string) target.ObjectRef {
	return target.ObjectRef{ClusterID: "c1", Group: "apps", Version: "v1", Kind: "Deployment", Namespace: ns, Name: name}
}

func TestGetObjectReturnsOnlyIdentityThroughThePlatform(t *testing.T) {
	h := newHarness(&fakeKubeReader{objects: map[string]unstructured.Unstructured{"web/api": obj("web", "api", "uid-1", "42")}})
	got, err := h.reader.GetObject(context.Background(), target.GetObjectRequest{Requester: u1, Ref: ref("web", "api")})
	if err != nil {
		t.Fatal(err)
	}
	want := target.ObservedObject{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "web", Name: "api", UID: "uid-1", ResourceVersion: "42", OwnerChain: []target.TargetIdentity{}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// Платформенный путь: право read, нужный кластер, одна операция и ровно один End.
	if len(h.requests) != 1 || h.requests[0].Permission != auth.PermRead || h.requests[0].ClusterID != "c1" || h.requests[0].Module != "target" {
		t.Fatalf("platform request: %+v", h.requests)
	}
	if h.ends.Load() != 1 || h.endErrs[0] != nil {
		t.Fatalf("End calls = %d %v, want exactly one success", h.ends.Load(), h.endErrs)
	}
}

func TestGetObjectCapturesExactControllerOwnerChain(t *testing.T) {
	pod := obj("web", "api", "pod-uid", "42")
	rs := obj("web", "api-rs", "rs-uid", "41")
	deployment := obj("web", "api-deployment", "deployment-uid", "40")
	controller := true
	pod.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "api-rs", UID: types.UID("rs-uid"), Controller: &controller,
	}})
	rs.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "apps/v1", Kind: "Deployment", Name: "api-deployment", UID: types.UID("deployment-uid"), Controller: &controller,
	}})
	h := newHarness(&fakeKubeReader{objects: map[string]unstructured.Unstructured{
		"web/api": pod, "web/api-rs": rs, "web/api-deployment": deployment,
	}})
	got, err := h.reader.GetObject(context.Background(), target.GetObjectRequest{
		Requester: u1, Ref: target.ObjectRef{ClusterID: "c1", Group: "", Version: "v1", Kind: "Pod", Namespace: "web", Name: "api"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Resource != "pods" || len(got.OwnerChain) != 2 {
		t.Fatalf("target resource or owner chain missing: %+v", got)
	}
	want := []target.TargetIdentity{
		{ClusterID: "c1", Group: "apps", Version: "v1", Kind: "ReplicaSet", Resource: "replicasets", Namespace: "web", Name: "api-rs", UID: "rs-uid"},
		{ClusterID: "c1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "web", Name: "api-deployment", UID: "deployment-uid"},
	}
	for i := range want {
		if got.OwnerChain[i] != want[i] {
			t.Fatalf("owner chain[%d] = %+v, want %+v", i, got.OwnerChain[i], want[i])
		}
	}
}

func TestRequesterMustBeTheSessionUser(t *testing.T) {
	h := newHarness(&fakeKubeReader{objects: map[string]unstructured.Unstructured{"web/api": obj("web", "api", "u", "1")}})
	for name, actor := range map[string]target.Actor{
		"another user":  {Kind: target.ActorUser, ID: "u2"},
		"system actor":  {Kind: target.ActorSystem, ID: "u1"},
		"scheduler":     {Kind: target.ActorScheduler, ID: "u1"},
		"no identifier": {Kind: target.ActorUser},
	} {
		_, err := h.reader.GetObject(context.Background(), target.GetObjectRequest{Requester: actor, Ref: ref("web", "api")})
		if !errors.Is(err, target.ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	// Операция, открытая для чужой сессии, закрывается (а не «повисает» в платформе).
	if h.ends.Load() != 1 {
		t.Fatalf("an operation opened for a mismatching requester must be ended: ends=%d", h.ends.Load())
	}
}

func TestErrorMappingDoesNotRevealExistence(t *testing.T) {
	cases := map[string]struct {
		begin error
		get   error
		want  error
	}{
		"no permission or unknown cluster": {begin: errors.New("denied"), want: target.ErrForbidden},
		"platform unavailable":             {begin: opsplatform.ErrUnavailable, want: target.ErrUnavailable},
		"begin canceled":                   {begin: context.Canceled, want: target.ErrUnavailable},
		"object not found":                 {get: opsplatform.ErrNotFound, want: target.ErrNotFound},
		"kind outside the allowlist":       {get: opsplatform.ErrForbidden, want: target.ErrForbidden},
		"kubernetes unavailable":           {get: opsplatform.ErrUnavailable, want: target.ErrUnavailable},
		"response too large":               {get: opsplatform.ErrTooLarge, want: target.ErrUnavailable},
		"unknown failure":                  {get: errors.New("weird"), want: target.ErrUnavailable},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(&fakeKubeReader{getErr: c.get})
			h.beginErr = c.begin
			_, err := h.reader.GetObject(context.Background(), target.GetObjectRequest{Requester: u1, Ref: ref("web", "api")})
			if !errors.Is(err, c.want) {
				t.Fatalf("= %v, want %v", err, c.want)
			}
			if c.begin == nil && h.ends.Load() != 1 {
				t.Fatalf("End calls = %d, want exactly one", h.ends.Load())
			}
		})
	}
}

func TestListObjectsMergesNamespacesAndEnforcesLimit(t *testing.T) {
	kube := &fakeKubeReader{objects: map[string]unstructured.Unstructured{
		"a/x": obj("a", "x", "1", "1"), "a/y": obj("a", "y", "2", "1"),
		"b/x": obj("b", "x", "3", "1"), "b/z": obj("b", "z", "4", "1"),
	}}
	h := newHarness(kube)
	req := target.ListObjectsRequest{Requester: u1, ClusterID: "c1", Group: "apps", Version: "v1", Kind: "Deployment", Namespaces: []string{"b", "a", "b"}, Limit: 3}
	got, err := h.reader.ListObjects(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// Детерминированный порядок и обрезка по Limit с Truncated, а не неограниченный набор.
	if !got.Truncated || len(got.Objects) != 3 || got.Objects[0].Name != "x" || got.Objects[0].Namespace != "a" ||
		got.Objects[1].Name != "y" || got.Objects[2].Namespace != "b" || got.Objects[2].Name != "x" {
		t.Fatalf("result: %+v", got)
	}
	if len(kube.lists) != 2 || kube.lists[0].Namespace != "a" || kube.lists[1].Namespace != "b" {
		t.Fatalf("namespaces are read once each in a stable order: %+v", kube.lists)
	}
	for _, l := range kube.lists {
		if l.Limit != 4 {
			t.Fatalf("each read is bounded to Limit+1: %+v", l)
		}
	}
	if len(h.requests) != 1 || h.ends.Load() != 1 {
		t.Fatalf("one platform operation per list: requests=%d ends=%d", len(h.requests), h.ends.Load())
	}
	// Без обрезки Truncated не выставляется.
	req.Limit = 10
	got, _ = h.reader.ListObjects(context.Background(), req)
	if got.Truncated || len(got.Objects) != 4 {
		t.Fatalf("within the limit: %+v", got)
	}
	// Truncated платформы пробрасывается.
	kube.truncated = true
	got, _ = h.reader.ListObjects(context.Background(), req)
	if !got.Truncated {
		t.Fatal("the platform's truncation must be reported")
	}
}

func TestListObjectsSelectorsAndRefusals(t *testing.T) {
	kube := &fakeKubeReader{}
	h := newHarness(kube)
	req := target.ListObjectsRequest{
		Requester: u1, ClusterID: "c1", Group: "apps", Version: "v1", Kind: "Deployment", Limit: 5,
		Labels: target.LabelSelector{
			MatchLabels:      map[string]string{"tier": "web", "app": "shop"},
			MatchExpressions: []target.LabelRequirement{{Key: "env", Operator: target.OpIn, Values: []string{"prod", "stage"}}, {Key: "legacy", Operator: target.OpDoesNotExist}},
		},
		Fields: []target.FieldRequirement{{Field: "metadata.name", Value: "api"}},
	}
	if _, err := h.reader.ListObjects(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if kube.lastList.LabelSelector != "app=shop,env in (prod,stage),!legacy,tier=web" || kube.lastList.FieldSelector != "metadata.name=api" || kube.lastList.Namespace != "" {
		t.Fatalf("selectors: %+v", kube.lastList)
	}
	// Значение с управляющим символом селектора — отказ всего запроса, а не молча более широкая выборка.
	reads := len(kube.lists)
	for name, mutate := range map[string]func(*target.ListObjectsRequest){
		"field value with a comma": func(r *target.ListObjectsRequest) {
			r.Fields = []target.FieldRequirement{{Field: "metadata.name", Value: "a,metadata.namespace=b"}}
		},
		"empty field name": func(r *target.ListObjectsRequest) { r.Fields = []target.FieldRequirement{{Value: "x"}} },
		"unknown label operator": func(r *target.ListObjectsRequest) {
			r.Labels.MatchExpressions = []target.LabelRequirement{{Key: "k", Operator: "Weird"}}
		},
		"invalid label key": func(r *target.ListObjectsRequest) {
			r.Labels = target.LabelSelector{MatchLabels: map[string]string{"bad key!": "v"}}
		},
		"zero limit": func(r *target.ListObjectsRequest) { r.Limit = 0 },
	} {
		r := req
		mutate(&r)
		if _, err := h.reader.ListObjects(context.Background(), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(kube.lists) != reads {
		t.Fatal("a refused request must not reach the cluster")
	}
}

func TestListObjectsFailureIsNeverAnEmptySuccess(t *testing.T) {
	kube := &fakeKubeReader{listErr: opsplatform.ErrUnavailable}
	h := newHarness(kube)
	got, err := h.reader.ListObjects(context.Background(), target.ListObjectsRequest{Requester: u1, ClusterID: "c1", Group: "apps", Version: "v1", Kind: "Deployment", Namespaces: []string{"a", "b"}, Limit: 5})
	if !errors.Is(err, target.ErrUnavailable) || len(got.Objects) != 0 {
		t.Fatalf("= %+v, %v; want unavailable and no partial result", got, err)
	}
	if h.ends.Load() != 1 || !errors.Is(h.endErrs[0], opsplatform.ErrUnavailable) {
		t.Fatalf("the failure must be reported to the platform: %v", h.endErrs)
	}
}

func TestCallerCancellationInterruptsTheRead(t *testing.T) {
	h := newHarness(&fakeKubeReader{block: true})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := h.reader.GetObject(ctx, target.GetObjectRequest{Requester: u1, Ref: ref("web", "api")})
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, target.ErrUnavailable) {
			t.Fatalf("= %v, want unavailable", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the caller's cancellation did not interrupt the platform read")
	}
	if h.ends.Load() != 1 {
		t.Fatalf("End calls = %d, want exactly one", h.ends.Load())
	}
	// Уже отменённый контекст — отказ до обращения к платформе.
	h2 := newHarness(&fakeKubeReader{})
	done, stop := context.WithCancel(context.Background())
	stop()
	if _, err := h2.reader.GetObject(done, target.GetObjectRequest{Requester: u1, Ref: ref("web", "api")}); !errors.Is(err, target.ErrUnavailable) || len(h2.requests) != 0 {
		t.Fatalf("canceled before start = %v, requests=%d", err, len(h2.requests))
	}
}

func TestLabelSelectorStringIsDeterministic(t *testing.T) {
	s := target.LabelSelector{MatchLabels: map[string]string{"b": "2", "a": "1", "c": "3"}}
	first, err := labelSelectorString(s)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if got, _ := labelSelectorString(s); got != first {
			t.Fatalf("non-deterministic: %q vs %q", got, first)
		}
	}
	if first != "a=1,b=2,c=3" {
		t.Fatalf("selector = %q", first)
	}
	if empty, _ := labelSelectorString(target.LabelSelector{}); empty != "" {
		t.Fatalf("empty selector = %q", empty)
	}
}
