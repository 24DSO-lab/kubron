// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type slowTarget struct{ delay time.Duration }

func (s slowTarget) Slow() (int, error) {
	time.Sleep(s.delay)
	return 1, nil
}

func startRPC(t *testing.T, target slowTarget) *httptest.Server {
	t.Helper()
	d, err := NewDispatcher(target, []string{"Slow"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/rpc/{method}", RPCHandler(d, nil))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func withBodyTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := rpcBodyReadTimeout
	rpcBodyReadTimeout = d
	t.Cleanup(func() { rpcBodyReadTimeout = old })
}

func rpcHeadFor(method string) string {
	return "POST /api/rpc/" + method + " HTTP/1.1\r\nHost: kubron\r\nContent-Type: application/json\r\n"
}

var rpcHead = rpcHeadFor("Slow")

func statusOf(t *testing.T, c net.Conn, wait time.Duration) string {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(wait))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("no response within %v: %v", wait, err)
	}
	return strings.TrimSpace(line)
}

// Клиент обещал тело, но присылает его слишком медленно: сервер отвечает 408 и отпускает соединение, а не ждёт
// бесконечно.
func TestRPCSlowBodyIsCutOff(t *testing.T) {
	withBodyTimeout(t, 200*time.Millisecond)
	srv := startRPC(t, slowTarget{})
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(rpcHead + "Content-Length: 100\r\n\r\n[")); err != nil { // 1 байт из 100, дальше тишина
		t.Fatal(err)
	}
	start := time.Now()
	status := statusOf(t, c, 3*time.Second)
	if !strings.Contains(status, "408") {
		t.Fatalf("status line = %q, want 408", status)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the slow body was cut off after %v, expected about the timeout", took)
	}
}

// Срок относится только к чтению тела: метод, который выполняется дольше срока, не обрывается.
func TestRPCBodyDeadlineDoesNotLimitMethodExecution(t *testing.T) {
	withBodyTimeout(t, 150*time.Millisecond)
	srv := startRPC(t, slowTarget{delay: 600 * time.Millisecond})
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(rpcHead + "Content-Length: 2\r\n\r\n[]")); err != nil {
		t.Fatal(err)
	}
	status := statusOf(t, c, 3*time.Second)
	if !strings.Contains(status, "200") {
		t.Fatalf("status line = %q, want 200: the method ran longer than the body deadline", status)
	}
}

// Обычный запрос с телом укладывается в срок и не страдает.
func TestRPCNormalBodyIsUnaffected(t *testing.T) {
	srv := startRPC(t, slowTarget{})
	res, err := http.Post(srv.URL+"/api/rpc/Slow", "application/json", strings.NewReader("[]"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

// Срок действует и в боевой цепочке обработчиков (заголовки безопасности, метрики): обёртки ResponseWriter должны
// пропускать http.ResponseController через Unwrap, иначе срок молча не ставится.
func TestRPCSlowBodyIsCutOffThroughTheFullHandlerChain(t *testing.T) {
	withBodyTimeout(t, 200*time.Millisecond)
	srv := httptest.NewServer(testHandler(t))
	t.Cleanup(srv.Close)
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(rpcHeadFor("Add") + "Content-Length: 100\r\n\r\n[")); err != nil {
		t.Fatal(err)
	}
	if status := statusOf(t, c, 3*time.Second); !strings.Contains(status, "408") {
		t.Fatalf("status line = %q, want 408: a ResponseWriter wrapper probably hides the deadline", status)
	}
}
