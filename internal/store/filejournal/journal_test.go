// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filejournal

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApplyCommitsAllFilesAndRecoveryIsIdempotent(t *testing.T) {
	root:=t.TempDir()
	if err:=os.WriteFile(filepath.Join(root,"one.json"),[]byte("old-one"),0o600);err!=nil{t.Fatal(err)}
	if err:=os.WriteFile(filepath.Join(root,"two.json"),[]byte("old-two"),0o600);err!=nil{t.Fatal(err)}
	j,err:=Open(root);if err!=nil{t.Fatal(err)}
	if err:=j.Apply([]Change{
		{Path:"one.json",Data:[]byte("new-one"),Mode:0o600},
		{Path:"two.json",Data:[]byte("new-two"),Mode:0o600},
	});err!=nil{t.Fatal(err)}
	for name,want:=range map[string]string{"one.json":"new-one","two.json":"new-two"}{
		got,err:=os.ReadFile(filepath.Join(root,name));if err!=nil{t.Fatal(err)}
		if string(got)!=want{t.Fatalf("%s = %q, want %q",name,got,want)}
	}
	if err:=j.Recover();err!=nil{t.Fatal(err)}
	if _,err:=Open(root);err!=nil{t.Fatal(err)}
}

func TestApplyRejectsUnsafeAndDuplicatePaths(t *testing.T) {
	j,err:=Open(t.TempDir());if err!=nil{t.Fatal(err)}
	if err:=j.Apply([]Change{{Path:"../escape",Data:[]byte("x")}});err==nil{t.Fatal("expected unsafe path error")}
	if err:=j.Apply([]Change{{Path:"same",Data:[]byte("x")},{Path:"same",Data:[]byte("y")}});err==nil{t.Fatal("expected duplicate path error")}
}
