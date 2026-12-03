// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package target_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

func covReason(rep target.ResolutionReport, cluster string) target.ReasonCode {
	for _, c := range rep.Coverage {
		if c.ClusterID == cluster {
			return c.Reason
		}
	}
	return "<none>"
}

func TestCompleteResolutionPublishesSnapshotWithUIDAndSeparateResourceVersion(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{
		obj("ConfigMap", "default", "cm", "uid-cm", "100"),
		obj("ConfigMap", "prod", "other", "uid-o", "7"),
		obj("Secret", "default", "s", "uid-s", "1"), // другой Kind — не выбирается
	}
	g := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "cm")}, Queries: []target.QuerySelector{cmQuery("c1")}})

	snap, rep, err := e.svc.CreateSnapshot(context.Background(), req(g))
	ok(t, err)
	if !rep.IsComplete() || rep.Outcome != target.OutcomeComplete {
		t.Fatalf("report must be complete: %+v", rep)
	}
	if snap.GroupID != g.ID || snap.GroupRevision != g.Revision || snap.Owner != orgA || snap.RequestedBy != user {
		t.Fatalf("snapshot provenance wrong: %+v", snap)
	}
	if len(snap.Targets) != 2 { // явный член и запрос пересекаются по cm — дедупликация
		t.Fatalf("targets = %+v", snap.Targets)
	}
	for _, tg := range snap.Targets {
		if tg.Identity.UID == "" || tg.ResourceVersion == "" {
			t.Fatalf("target without UID or observed version: %+v", tg)
		}
	}
	if len(snap.Owners) != 1 || snap.Owners[0].Owner != orgA {
		t.Fatalf("owner observation missing: %+v", snap.Owners)
	}
	got, err := e.svc.GetSnapshot(context.Background(), user, snap.ID)
	ok(t, err)
	if !reflect.DeepEqual(got.Targets, snap.Targets) {
		t.Fatal("stored snapshot differs from published")
	}
	// Доверенный requester передан в ClusterReader.
	for _, r := range e.reader.Requesters {
		if r != user {
			t.Fatalf("reader got requester %+v", r)
		}
	}
}

func TestPartialReportNeverBecomesSnapshot(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "1")}
	e.reader.Err = map[string]error{"c2": &target.Error{Kind: target.KindUnavailable}}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1", "c2")}})

	rep, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err) // preview допускает partial
	if rep.Outcome != target.OutcomePartial || rep.IsComplete() {
		t.Fatalf("expected partial: %+v", rep)
	}
	if covReason(rep, "c2") != target.ReasonClusterUnavailable || covReason(rep, "c1") != "" {
		t.Fatalf("coverage wrong: %+v", rep.Coverage)
	}
	if len(rep.Targets) != 1 || rep.Targets[0].Identity.ClusterID != "c1" {
		t.Fatalf("diagnostic targets wrong: %+v", rep.Targets)
	}

	snap, rep2, err := e.svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrIncomplete)
	if snap.ID != "" || rep2.Outcome != target.OutcomePartial {
		t.Fatalf("partial must not yield a snapshot: %+v", snap)
	}
	if e.backend.SnapshotCount() != 0 {
		t.Fatal("a snapshot was stored for a partial resolution")
	}
	// Прямое преобразование partial → snapshot отклоняется тоже, даже если report «подправлен».
	_, err = target.NewSnapshot(rep, "ts-x", user)
	is(t, err, target.ErrIncomplete)
	forged := rep.Clone()
	forged.Outcome = target.OutcomeComplete
	_, err = target.NewSnapshot(forged, "ts-x", user)
	is(t, err, target.ErrIncomplete) // coverage/issues всё ещё partial
}

func TestMissingUIDIsExcludedAndNeverSubstituted(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{
		obj("ConfigMap", "default", "good", "u-good", "1"),
		obj("ConfigMap", "default", "nouid", "", "2"),
	}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	rep, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err)
	if rep.Outcome != target.OutcomePartial || covReason(rep, "c1") != target.ReasonTargetIdentityIncompl {
		t.Fatalf("missing UID must make the report partial: %+v", rep)
	}
	for _, tg := range rep.Targets {
		if tg.Identity.Name == "nouid" || tg.Identity.UID == "" {
			t.Fatalf("object without UID was included: %+v", tg)
		}
	}
	_, _, err = e.svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrIncomplete)
}

func TestDuplicateAndAmbiguousIdentity(t *testing.T) {
	t.Run("exact duplicates collapse", func(t *testing.T) {
		e := newEnv(t, nil)
		e.reader.Objects["c1"] = []targettestObject{
			obj("ConfigMap", "default", "a", "u1", "1"),
			obj("ConfigMap", "default", "a", "u1", "2"), // тот же объект, иная ResourceVersion
		}
		g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
		snap, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
		ok(t, err)
		if len(snap.Targets) != 1 {
			t.Fatalf("targets = %+v", snap.Targets)
		}
	})
	t.Run("same name with different UIDs is ambiguous and dropped", func(t *testing.T) {
		e := newEnv(t, nil)
		e.reader.Objects["c1"] = []targettestObject{
			obj("ConfigMap", "default", "a", "u-old", "1"),
			obj("ConfigMap", "default", "a", "u-new", "2"),
			obj("ConfigMap", "default", "b", "u-b", "3"),
		}
		g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
		rep, err := e.svc.PreviewResolution(context.Background(), req(g))
		ok(t, err)
		if rep.Outcome != target.OutcomePartial || covReason(rep, "c1") != target.ReasonTargetIdentityIncompl {
			t.Fatalf("ambiguity must be reported: %+v", rep)
		}
		if len(rep.Targets) != 1 || rep.Targets[0].Identity.Name != "b" {
			t.Fatalf("ambiguous objects must be excluded: %+v", rep.Targets)
		}
	})
	t.Run("one UID for different objects is ambiguous", func(t *testing.T) {
		e := newEnv(t, nil)
		e.reader.Objects["c1"] = []targettestObject{
			obj("ConfigMap", "default", "a", "same", "1"),
			obj("ConfigMap", "default", "b", "same", "1"),
		}
		g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
		rep, err := e.svc.PreviewResolution(context.Background(), req(g))
		ok(t, err)
		if len(rep.Targets) != 0 || rep.Outcome != target.OutcomePartial {
			t.Fatalf("%+v", rep)
		}
	})
	t.Run("snapshot validation rejects ambiguity directly", func(t *testing.T) {
		e := newEnv(t, nil)
		e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "1")}
		g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
		snap, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
		ok(t, err)
		dup := snap.Clone()
		dup.Targets = append(dup.Targets, dup.Targets[0])
		dup.Coverage[0].Targets = 2
		is(t, dup.Validate(), target.ErrInvalid)
		amb := snap.Clone()
		other := amb.Targets[0]
		other.Identity.UID = "u2"
		amb.Targets = append(amb.Targets, other)
		amb.Coverage[0].Targets = 2
		is(t, amb.Validate(), target.ErrInvalid)
	})
}

func TestResourceVersionIsNotIdentity(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "10")}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	s1, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
	ok(t, err)

	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "999")} // объект обновился
	s2, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
	ok(t, err)
	if s1.Targets[0].Identity != s2.Targets[0].Identity {
		t.Fatal("ResourceVersion leaked into identity")
	}
	if s1.Targets[0].ResourceVersion != "10" || s2.Targets[0].ResourceVersion != "999" {
		t.Fatal("ResourceVersion must be stored separately as observed version")
	}
	// Опубликованный snapshot не изменился при новом resolution.
	again, err := e.svc.GetSnapshot(context.Background(), user, s1.ID)
	ok(t, err)
	if again.Targets[0].ResourceVersion != "10" {
		t.Fatal("published snapshot was rewritten")
	}

	// Delete/recreate: тот же namespace/name, но новый UID — другая identity.
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u-recreated", "1")}
	s3, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
	ok(t, err)
	if s3.Targets[0].Identity == s1.Targets[0].Identity || s3.Targets[0].Identity.UID != "u-recreated" {
		t.Fatal("recreated object must have a different identity")
	}
	// ResourceVersion не входит в сравнимую identity на уровне типа.
	a := target.TargetIdentity{ClusterID: "c", Version: "v1", Kind: "K", Name: "n", UID: "u"}
	if a != (target.ResolvedTarget{Identity: a, ResourceVersion: "1"}).Identity {
		t.Fatal("identity comparison must ignore ResourceVersion")
	}
}

func TestEmptyResultIsCompleteSnapshot(t *testing.T) {
	e := newEnv(t, nil)
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	snap, rep, err := e.svc.CreateSnapshot(context.Background(), req(g))
	ok(t, err)
	if !rep.IsComplete() || len(snap.Targets) != 0 || len(snap.Coverage) != 1 {
		t.Fatalf("%+v", snap)
	}
}

func TestMissingExplicitMemberIsReported(t *testing.T) {
	e := newEnv(t, nil)
	g := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "gone")}})
	rep, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err)
	if covReason(rep, "c1") != target.ReasonTargetNotFound || rep.Outcome != target.OutcomePartial {
		t.Fatalf("%+v", rep)
	}
	_, _, err = e.svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrIncomplete)
}

// swapReader подменяет ответ на явный член: имитация некорректного/враждебного адаптера.
type swapReader struct {
	target.ClusterReader
	mutate func(target.ObservedObject) target.ObservedObject
}

func (r swapReader) GetObject(ctx context.Context, q target.GetObjectRequest) (target.ObservedObject, error) {
	o, err := r.ClusterReader.GetObject(ctx, q)
	if err != nil {
		return o, err
	}
	return r.mutate(o), nil
}

func TestMismatchedObjectFromReaderIsRejected(t *testing.T) {
	cases := map[string]func(target.ObservedObject) target.ObservedObject{
		"different name": func(o target.ObservedObject) target.ObservedObject { o.Name = "other"; return o },
		"different kind": func(o target.ObservedObject) target.ObservedObject { o.Kind = "Secret"; return o },
		"different ns":   func(o target.ObservedObject) target.ObservedObject { o.Namespace = "kube-system"; return o },
		"empty uid":      func(o target.ObservedObject) target.ObservedObject { o.UID = ""; return o },
		"unsafe uid":     func(o target.ObservedObject) target.ObservedObject { o.UID = "a/b"; return o },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "cm", "u1", "1")}
			svc, err := target.NewService(target.Deps{
				Backend: e.backend, Access: e.access, Owners: e.owners,
				Reader: swapReader{ClusterReader: e.reader, mutate: mut},
				IDs:    &targettest.SeqIDs{},
			})
			ok(t, err)
			g := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "cm")}})
			rep, err := svc.PreviewResolution(context.Background(), req(g))
			ok(t, err)
			if len(rep.Targets) != 0 || covReason(rep, "c1") != target.ReasonTargetIdentityIncompl {
				t.Fatalf("mismatched object must not become a target: %+v", rep)
			}
		})
	}
}

func TestGroupRevisionRaceDuringResolution(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "1")}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})

	fired := false
	e.reader.OnCall = func(int) {
		if fired {
			return
		}
		fired = true
		_, err := e.svc.UpdateGroup(context.Background(), user, g.ID, g.Revision, target.GroupContent{Name: "renamed", Selector: g.Selector})
		ok(t, err)
	}
	_, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrGroupRevisionChanged)
	if e.backend.SnapshotCount() != 0 {
		t.Fatal("snapshot published for a revision that changed during resolution")
	}
	// Preview ведёт себя так же: результат по устаревшей revision не отдаётся.
	_, err = e.svc.PreviewResolution(context.Background(), req(g))
	is(t, err, target.ErrStaleRevision) // ExpectedRevision уже устарела
}

func TestAtomicPublishClosesTheRecheckGap(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "1")}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})

	// Повторное чтение revision проходит успешно, но группа меняется МЕЖДУ ним и записью snapshot'а.
	e.backend.BeforePublish = func() {
		_, err := e.svc.UpdateGroup(context.Background(), user, g.ID, g.Revision, target.GroupContent{Name: "raced", Selector: g.Selector})
		ok(t, err)
	}
	_, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrGroupRevisionChanged)
	if e.backend.SnapshotCount() != 0 {
		t.Fatal("snapshot slipped through the gap between re-read and write")
	}
	// Без гонки та же операция по новой revision проходит.
	e.backend.BeforePublish = nil
	cur, err := e.svc.GetGroup(context.Background(), user, g.ID)
	ok(t, err)
	_, _, err = e.svc.CreateSnapshot(context.Background(), req(cur))
	ok(t, err)
}

func TestStaleAndDeactivatedGroupsAreNotResolved(t *testing.T) {
	e := newEnv(t, nil)
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	r := req(g)
	r.ExpectedRevision = 0
	_, err := e.svc.PreviewResolution(context.Background(), r)
	is(t, err, target.ErrInvalid) // 0 не wildcard
	r.ExpectedRevision = 99
	_, err = e.svc.PreviewResolution(context.Background(), r)
	is(t, err, target.ErrStaleRevision)

	d, err := e.svc.DeactivateGroup(context.Background(), user, g.ID, g.Revision)
	ok(t, err)
	_, err = e.svc.PreviewResolution(context.Background(), req(d))
	is(t, err, target.ErrDeactivated)
}

func TestOwnershipChangeDuringResolution(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "1")}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	e.owners.OnResolve = func(id string, call int) {
		if id == "c1" && call == 2 { // повторное чтение каталога видит нового владельца
			e.owners.Owners["c1"] = target.ClusterOwner{OrgID: "org-a", TeamID: "team-1"}
		}
	}
	_, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrConflict)
	if !strings.Contains(err.Error(), string(target.ReasonOwnershipUnresolved)) {
		t.Fatalf("wrong reason: %v", err)
	}
	if e.backend.SnapshotCount() != 0 {
		t.Fatal("snapshot published after ownership change")
	}
	// Новая resolution блокируется, пока владелец несовместим (fail closed, без повышения scope).
	e.owners.OnResolve = nil
	rep, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err)
	if covReason(rep, "c1") != target.ReasonClusterNotVisible || rep.Outcome != target.OutcomePartial {
		t.Fatalf("%+v", rep)
	}
}

func TestOwnershipFailuresFailClosed(t *testing.T) {
	e := newEnv(t, nil)
	e.owners.Err = map[string]error{"c2": &target.Error{Kind: target.KindUnavailable}}
	e.owners.Owners["bad"] = target.ClusterOwner{OrgID: "", TeamID: "team-1"} // неполный scope
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1", "c2", "bad", "unknown")}})
	rep, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err)
	want := map[string]target.ReasonCode{
		"c1": "", "c2": target.ReasonOwnershipUnresolved, "bad": target.ReasonOwnershipUnresolved,
		"unknown": target.ReasonClusterNotVisible,
	}
	for c, w := range want {
		if got := covReason(rep, c); got != w {
			t.Errorf("%s: got %q want %q", c, got, w)
		}
	}
	for _, o := range rep.Owners {
		if o.ClusterID != "c1" {
			t.Fatalf("owner observation recorded for an unresolved cluster: %+v", o)
		}
	}
}

func TestCrossTenantMetadataDoesNotLeak(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["x1"] = []targettestObject{obj("ConfigMap", "default", "SECRET-NAME", "SECRET-UID", "1")}
	foreign := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("x1", "SECRET-NAME")}})
	unknown := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("zz", "SECRET-NAME")}})

	repF, err := e.svc.PreviewResolution(context.Background(), req(foreign))
	ok(t, err)
	repU, err := e.svc.PreviewResolution(context.Background(), req(unknown))
	ok(t, err)

	// Чужой кластер неотличим от несуществующего.
	if covReason(repF, "x1") != target.ReasonClusterNotVisible || covReason(repU, "zz") != target.ReasonClusterNotVisible {
		t.Fatalf("foreign=%+v unknown=%+v", repF.Coverage, repU.Coverage)
	}
	if len(repF.Targets) != 0 || len(repF.Owners) != 0 {
		t.Fatalf("foreign metadata in report: %+v", repF)
	}
	dump := fmt.Sprintf("%+v", repF)
	for _, leak := range []string{"org-b", "SECRET-NAME", "SECRET-UID"} {
		if strings.Contains(dump, leak) {
			t.Fatalf("report leaks %q: %s", leak, dump)
		}
	}
	if e.reader.Calls != 0 {
		t.Fatal("reader was called for an incompatible cluster")
	}
	// Группа чужого tenant'а неотличима от несуществующей.
	other := newEnv(t, nil)
	og := other.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	_ = og
	e.access.Scopes = []target.OwnerScope{orgB}
	_, err = e.svc.GetGroup(context.Background(), user, foreign.ID)
	is(t, err, target.ErrNotFound)
	_, err = e.svc.PreviewResolution(context.Background(), req(foreign))
	is(t, err, target.ErrNotFound)
	_, err = e.svc.GetGroup(context.Background(), user, "tg-does-not-exist")
	is(t, err, target.ErrNotFound)
	// Тексты ошибок не содержат значений.
	_, err = e.svc.GetGroup(context.Background(), user, foreign.ID)
	if strings.Contains(err.Error(), foreign.ID) {
		t.Fatalf("error text contains an identifier: %v", err)
	}
}

func TestReaderForbiddenAndUnavailableMapToStableReasons(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Err = map[string]error{
		"c1": target.ErrForbidden,
		"c2": &target.Error{Kind: target.KindUnavailable},
		"c3": fmt.Errorf("raw API error: token=%s", "SHOULD-NOT-LEAK"),
	}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1", "c2", "c3")}})
	rep, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err)
	if covReason(rep, "c1") != target.ReasonClusterNotVisible || covReason(rep, "c2") != target.ReasonClusterUnavailable ||
		covReason(rep, "c3") != target.ReasonClusterUnavailable {
		t.Fatalf("%+v", rep.Coverage)
	}
	if strings.Contains(fmt.Sprintf("%+v", rep), "SHOULD-NOT-LEAK") {
		t.Fatal("raw dependency error leaked into the report")
	}
}

func TestSelectorBoundsAreServerSide(t *testing.T) {
	t.Run("targets cap cannot be raised by the client", func(t *testing.T) {
		lim := target.DefaultLimits()
		lim.MaxTargets = 2
		e := newEnv(t, &lim)
		e.reader.Objects["c1"] = []targettestObject{
			obj("ConfigMap", "default", "a", "u1", "1"), obj("ConfigMap", "default", "b", "u2", "1"),
			obj("ConfigMap", "default", "c", "u3", "1"),
		}
		g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
		r := req(g)
		r.Options.MaxTargets = 1_000_000 // попытка поднять предел
		rep, err := e.svc.PreviewResolution(context.Background(), r)
		ok(t, err)
		if rep.Outcome != target.OutcomePartial || covReason(rep, "c1") != target.ReasonSelectorLimitExceeded || len(rep.Targets) > 2 {
			t.Fatalf("server cap not enforced: %+v", rep)
		}
		_, _, err = e.svc.CreateSnapshot(context.Background(), r)
		is(t, err, target.ErrIncomplete)
		// Клиент может сузить предел.
		r.Options.MaxTargets = 1
		rep, _ = e.svc.PreviewResolution(context.Background(), r)
		if len(rep.Targets) != 1 || rep.Outcome != target.OutcomePartial {
			t.Fatalf("narrowed cap ignored: %+v", rep)
		}
		r.Options.MaxTargets = -1
		_, err = e.svc.PreviewResolution(context.Background(), r)
		is(t, err, target.ErrInvalid)
	})
	t.Run("query budget bounds reader calls", func(t *testing.T) {
		lim := target.DefaultLimits()
		lim.MaxQueryBudget = 3
		e := newEnv(t, &lim)
		for _, n := range []string{"a", "b", "c"} {
			e.reader.Objects["c1"] = append(e.reader.Objects["c1"], obj("ConfigMap", "default", n, "u-"+n, "1"))
		}
		g := e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "a"), member("c1", "b"), member("c1", "c")}})
		_, _, err := e.svc.CreateSnapshot(context.Background(), req(g))
		ok(t, err)
		if e.reader.Calls != 3 {
			t.Fatalf("calls = %d", e.reader.Calls)
		}
		// Предел сужен после сохранения группы: resolution отказывает, а не выполняет неограниченные запросы.
		tight := target.DefaultLimits()
		tight.MaxQueryBudget = 2
		svc, err := target.NewService(target.Deps{Backend: e.backend, Access: e.access, Owners: e.owners, Reader: e.reader, Limits: &tight})
		ok(t, err)
		before := e.reader.Calls
		_, err = svc.PreviewResolution(context.Background(), req(g))
		is(t, err, target.ErrInvalid)
		if e.reader.Calls != before {
			t.Fatal("reader was called for a selector over the server budget")
		}
	})
	t.Run("reader truncation is reported as limit exceeded", func(t *testing.T) {
		e := newEnv(t, nil)
		for i := 0; i < 5; i++ {
			e.reader.Objects["c1"] = append(e.reader.Objects["c1"], obj("ConfigMap", "default", fmt.Sprintf("n%d", i), fmt.Sprintf("u%d", i), "1"))
		}
		g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
		r := req(g)
		r.Options.MaxTargets = 2
		rep, err := e.svc.PreviewResolution(context.Background(), r)
		ok(t, err)
		if covReason(rep, "c1") != target.ReasonSelectorLimitExceeded || len(rep.Targets) > 2 {
			t.Fatalf("%+v", rep)
		}
	})
}

func TestResolutionTimeoutAndCancellation(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "a", "u1", "1")}
	e.reader.Delay = 400 * time.Millisecond
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	r := req(g)
	r.Options.Timeout = 30 * time.Millisecond
	start := time.Now()
	_, _, err := e.svc.CreateSnapshot(context.Background(), r)
	is(t, err, target.ErrUnavailable)
	if !strings.Contains(err.Error(), string(target.ReasonResolutionTimeout)) {
		t.Fatalf("wrong reason: %v", err)
	}
	if time.Since(start) > 300*time.Millisecond {
		t.Fatal("timeout was not enforced")
	}
	if e.backend.SnapshotCount() != 0 {
		t.Fatal("snapshot published after timeout")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = e.svc.PreviewResolution(ctx, req(g))
	is(t, err, target.ErrUnavailable)
}

func TestReasonCodesAreDeterministicAndStable(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Err = map[string]error{"c2": &target.Error{Kind: target.KindUnavailable}}
	e.reader.Objects["c1"] = []targettestObject{
		obj("ConfigMap", "default", "a", "u1", "1"), obj("ConfigMap", "default", "x", "", "1"),
		obj("ConfigMap", "default", "dup", "d1", "1"), obj("ConfigMap", "default", "dup", "d2", "1"),
	}
	g := e.group(orgA, target.SelectorDefinition{
		Members: []target.ObjectRef{member("c1", "missing")}, Queries: []target.QuerySelector{cmQuery("c3", "c2", "c1", "x1")},
	})
	first, err := e.svc.PreviewResolution(context.Background(), req(g))
	ok(t, err)
	for i := 0; i < 5; i++ {
		again, err := e.svc.PreviewResolution(context.Background(), req(g))
		ok(t, err)
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("resolution is not deterministic:\n%+v\n%+v", first, again)
		}
	}
	known := map[target.ReasonCode]bool{}
	for _, c := range target.ReasonCodes() {
		known[c] = true
	}
	for _, is := range first.Issues {
		if !known[is.Reason] {
			t.Fatalf("report uses a code outside the stable set: %q", is.Reason)
		}
	}
	for i := 1; i < len(first.Coverage); i++ {
		if first.Coverage[i-1].ClusterID >= first.Coverage[i].ClusterID {
			t.Fatal("coverage is not sorted")
		}
	}
}

func TestReasonCodesDocumented(t *testing.T) {
	doc := readFile(t, "../../docs/adr/0055-consistent-target-resolution-and-immutable-snapshots.md")
	for _, c := range target.ReasonCodes() {
		if !strings.Contains(doc, "`"+string(c)+"`") {
			t.Errorf("reason code %q is not documented in ADR-0055", c)
		}
	}
}

type consistencyTestKey struct{}

type testConsistencyBoundary struct{}

func (testConsistencyBoundary) Held(ctx context.Context) bool {
	return ctx.Value(consistencyTestKey{}) == true
}

func (b testConsistencyBoundary) Current(ctx context.Context) (uint64, error) {
	if !b.Held(ctx) {
		return 0, target.ErrUnavailable
	}
	return 1, nil
}

func (b testConsistencyBoundary) WithExclusive(ctx context.Context, fn func(context.Context) error) error {
	if b.Held(ctx) {
		return target.ErrUnavailable
	}
	return fn(context.WithValue(ctx, consistencyTestKey{}, true))
}

type consistencyOwners struct {
	target.OwnershipResolver
	boundary testConsistencyBoundary
	calls    *int
}

func (o consistencyOwners) ResolveClusterOwner(ctx context.Context, id string) (target.ClusterOwner, error) {
	if *o.calls > 0 && !o.boundary.Held(ctx) {
		return target.ClusterOwner{}, target.ErrUnavailable
	}
	*o.calls++
	return o.OwnershipResolver.ResolveClusterOwner(ctx, id)
}

type consistencyBackend struct {
	target.Backend
	boundary testConsistencyBoundary
}

func (b consistencyBackend) PublishSnapshot(ctx context.Context, snapshot target.TargetSnapshot) (target.TargetSnapshot, error) {
	if !b.boundary.Held(ctx) {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	return b.Backend.PublishSnapshot(ctx, snapshot)
}

func TestCreateSnapshotHoldsConsistencyBoundaryFromOwnershipThroughPublish(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "cm", "uid-cm", "100")}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	boundary := testConsistencyBoundary{}
	ownerCalls := 0
	svc, err := target.NewService(target.Deps{
		Backend: consistencyBackend{Backend: e.backend, boundary: boundary},
		Owners:  consistencyOwners{OwnershipResolver: e.owners, boundary: boundary, calls: &ownerCalls},
		Reader:  e.reader, Access: e.access, Consistency: boundary,
		Clock: target.ClockFunc(func() time.Time { return t0 }), IDs: &targettest.SeqIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := svc.CreateSnapshot(context.Background(), req(g))
	ok(t, err)
	if snapshot.ID == "" || e.backend.SnapshotCount() != 1 {
		t.Fatalf("snapshot was not published under consistency boundary: %+v", snapshot)
	}
}

func TestCreateSnapshotPreservesDomainErrorAcrossConsistencyBoundary(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Err = map[string]error{"c1": &target.Error{Kind: target.KindUnavailable}}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	boundary := testConsistencyBoundary{}
	ownerCalls := 0
	svc, err := target.NewService(target.Deps{
		Backend: consistencyBackend{Backend: e.backend, boundary: boundary},
		Owners: consistencyOwners{OwnershipResolver: e.owners, boundary: boundary, calls: &ownerCalls},
		Reader: e.reader, Access: e.access, Consistency: boundary,
		Clock: target.ClockFunc(func() time.Time { return t0 }), IDs: &targettest.SeqIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrIncomplete)
}

type changingConsistencyBoundary struct {
	calls int
}

func (changingConsistencyBoundary) Held(ctx context.Context) bool {
	return ctx.Value(consistencyTestKey{}) == true
}

func (b *changingConsistencyBoundary) Current(ctx context.Context) (uint64, error) {
	if !b.Held(ctx) {
		return 0, target.ErrUnavailable
	}
	b.calls++
	if b.calls == 1 {
		return 1, nil
	}
	return 2, nil
}

func (b *changingConsistencyBoundary) WithExclusive(ctx context.Context, fn func(context.Context) error) error {
	if b.Held(ctx) {
		return target.ErrUnavailable
	}
	return fn(context.WithValue(ctx, consistencyTestKey{}, true))
}

func TestCreateSnapshotRejectsTrustedFactMutationDuringResolution(t *testing.T) {
	e := newEnv(t, nil)
	e.reader.Objects["c1"] = []targettestObject{obj("ConfigMap", "default", "cm", "uid-cm", "100")}
	g := e.group(orgA, target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("c1")}})
	boundary := &changingConsistencyBoundary{}
	svc, err := target.NewService(target.Deps{
		Backend: e.backend, Owners: e.owners, Reader: e.reader, Access: e.access, Consistency: boundary,
		Clock: target.ClockFunc(func() time.Time { return t0 }), IDs: &targettest.SeqIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.CreateSnapshot(context.Background(), req(g))
	is(t, err, target.ErrGroupRevisionChanged)
	if e.backend.SnapshotCount() != 0 {
		t.Fatal("snapshot was published after the trusted-facts revision changed")
	}
}
