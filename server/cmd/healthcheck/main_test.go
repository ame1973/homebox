package main

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeValidatesLocalHTTPSAndResponse(t *testing.T) {
	var expectedHost string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/health/live" || r.Host != expectedHost {
			t.Errorf("unexpected liveness request")
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()
	expectedHost = strings.TrimPrefix(server.URL, "https://")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	target := strings.TrimPrefix(server.URL, "https://")
	if err := probe(context.Background(), server.URL, ca, target); err != nil {
		t.Fatal(err)
	}
	if err := probe(context.Background(), "https://example.invalid", ca, target); err == nil {
		t.Fatal("accepted a certificate for a different hostname")
	}
	if err := probe(context.Background(), server.URL, []byte("not a certificate"), target); err == nil {
		t.Fatal("accepted invalid trust material")
	}
}

func TestProbeRejectsInvalidOriginsAndResponses(t *testing.T) {
	for _, origin := range []string{"", "http://localhost", "https://localhost/", "https://localhost?", "https://user@localhost", "https://localhost/#x"} {
		if err := probe(context.Background(), origin, nil, "127.0.0.1:1"); err == nil {
			t.Errorf("accepted origin %q", origin)
		}
	}
	for name, handler := range map[string]http.HandlerFunc{
		"error": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/api/v1/health/live", http.StatusFound)
		},
		"bad-json": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"bad"}`)) },
		"oversize": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat(" ", 1025))) },
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(handler)
			defer server.Close()
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			if err := probe(context.Background(), server.URL, ca, strings.TrimPrefix(server.URL, "https://")); err == nil {
				t.Fatal("accepted an invalid liveness response")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := probe(ctx, "https://localhost", []byte("invalid"), "127.0.0.1:1"); err == nil {
		t.Fatal("accepted a canceled or invalid probe")
	}
}

func TestReadCALimitsInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ca.pem")
	if _, err := readCA(path); err == nil {
		t.Fatal("accepted a missing CA")
	}
	if err := os.WriteFile(path, []byte("CA"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := readCA(path); err != nil || string(data) != "CA" {
		t.Fatalf("read CA: %q %v", data, err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", maxCABytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCA(path); err == nil {
		t.Fatal("accepted an oversized CA")
	}
}

func TestProbeHonorsDeadline(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := probe(ctx, server.URL, ca, strings.TrimPrefix(server.URL, "https://")); err == nil {
		t.Fatal("accepted a response after deadline")
	}
}
