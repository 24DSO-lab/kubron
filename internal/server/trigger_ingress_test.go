// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestTriggerIngressHandlerMethodAndContentTypeGuards(t *testing.T) {
	handler := NewTriggerIngressHandler(nil)
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/triggers", nil))
	if get.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d", get.Code)
	}
	post := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/triggers", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "text/plain")
	handler.ServeHTTP(post, req)
	if post.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("content type status = %d", post.Code)
	}
}

func TestTriggerIngressHandlerRejectsOversizedBody(t *testing.T) {
	handler := NewTriggerIngressHandler(&trigger.Ingress{})
	body := strings.NewReader(strings.Repeat("x", 64<<10+1))
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/triggers", body)
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d", recorder.Code)
	}
}


func TestNewHandlerRegistersTriggerIngressOnlyWhenConfigured(t *testing.T) {
	d := &Dispatcher{}
	configured := NewHandler(d, nil, nil, WithTriggerIngress(&trigger.Ingress{}))
	req := httptest.NewRequest(http.MethodGet, "/api/triggers", nil)
	rec := httptest.NewRecorder()
	configured.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("configured trigger route status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}

	unconfigured := NewHandler(d, nil, nil)
	rec = httptest.NewRecorder()
	unconfigured.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/triggers", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unconfigured trigger route status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}
