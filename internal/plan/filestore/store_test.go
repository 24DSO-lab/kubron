// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

type testRevisionValidator struct{}
func (testRevisionValidator) ValidateRevisionVector(context.Context,plan.OwnerScope,plan.RevisionVector)error{return nil}

func TestOpenRecoversBeforeExposingRepository(t *testing.T) {
	if runtime.GOOS=="windows" { t.Skip("directory durability is intentionally unsupported on Windows") }
	root:=t.TempDir()
	coord:=revisioncoord.New()
	s,err:=Open(root,coord,testRevisionValidator{},Options{})
	if err!=nil{t.Fatal(err)}
	owner:=plan.OwnerScope{Kind:plan.OwnerOrganization,OrganizationID:"org-1"}
	if _,err:=s.GetPlan(context.Background(),owner,"missing");!errors.Is(err,plan.ErrNotFound){t.Fatalf("GetPlan: %v",err)}
	events,err:=s.ListApprovals(context.Background(),owner,"missing")
	if err!=nil||len(events)!=0{t.Fatalf("ListApprovals = %v, %v",events,err)}
	if _,err:=Open(root,coord,testRevisionValidator{},Options{});err!=nil{t.Fatalf("reopen: %v",err)}
}

func TestOpenRequiresRevisionFenceAndValidator(t *testing.T) {
	if _,err:=Open(t.TempDir(),nil,testRevisionValidator{},Options{});!errors.Is(err,plan.ErrUnavailable){t.Fatalf("nil coordinator: %v",err)}
	if _,err:=Open(t.TempDir(),revisioncoord.New(),nil,Options{});!errors.Is(err,plan.ErrUnavailable){t.Fatalf("nil validator: %v",err)}
}
