package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func testLeafFiles(t *testing.T, leaf *x509.Certificate) (string, string, *x509.CertPool) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return writeTestCertificateFiles(t, privateDirectory(t), tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key})
}

func TestServeRejectsInvalidTLSLeafBeforeReportingReady(t *testing.T) {
	database, web := serverFixture(t)
	now := time.Now()
	for _, tc := range []struct {
		name, origin, dns string
		from, until       time.Duration
		want              string
	}{
		{"wrong DNS", "https://other.test:8443", "inventory.test", -time.Hour, time.Hour, "public origin"},
		{"wrong IP", "https://192.0.2.10", "inventory.test", -time.Hour, time.Hour, "public origin"},
		{"IP as DNS", "https://192.0.2.10", "192.0.2.10", -time.Hour, time.Hour, "public origin"},
		{"common name only", "https://inventory.test", "", -time.Hour, time.Hour, "public origin"},
		{"derived IP missing", "", "", -time.Hour, time.Hour, "public origin"},
		{"expired", "https://inventory.test", "inventory.test", -2 * time.Hour, -time.Hour, "expired"},
		{"not yet valid", "", "inventory.test", time.Hour, 2 * time.Hour, "not yet valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := &x509.Certificate{
				Subject:   pkix.Name{CommonName: "inventory.test"},
				NotBefore: now.Add(tc.from), NotAfter: now.Add(tc.until),
				IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
			}
			if tc.dns != "" {
				leaf.DNSNames = []string{tc.dns}
			} else {
				leaf.IPAddresses = nil
			}
			cert, key, _ := testLeafFiles(t, leaf)
			args := []string{"--listen", "127.0.0.1:0", "--database", database, "--web-dir", web,
				"--tls-cert", cert, "--tls-key", key, "--public-origin", tc.origin}
			// Stop even a regressed server at the readiness write, before serving requests.
			err := serve(t.Context(), args, failedOutput{}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), ".test") || strings.Contains(err.Error(), key) {
				t.Fatalf("expected redacted TLS rejection (%s), got %v", tc.want, err)
			}
		})
	}
}

func TestServeTLSChecksPublicDNSInsteadOfListenerIP(t *testing.T) {
	database, web := serverFixture(t)
	now := time.Now()
	cert, key, roots := testLeafFiles(t, &x509.Certificate{
		DNSNames: []string{"inventory.test"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
	})
	ready, _ := startServe(t, "--listen", "127.0.0.1:0", "--database", database, "--web-dir", web,
		"--tls-cert", cert, "--tls-key", key, "--public-origin", "https://inventory.test:8443")
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "inventory.test", MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+ready["listening"]+"/api/v1/health/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "inventory.test:8443"
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 {
		t.Fatal("verified public hostname did not reach the loopback HTTPS service")
	}
}

func TestTLSLeafValidityBoundariesWithoutCachedLeaf(t *testing.T) {
	start := time.Unix(1800000000, 0)
	end := start.Add(time.Hour)
	cert, key, _ := testLeafFiles(t, &x509.Certificate{
		IPAddresses: []net.IP{net.IPv6loopback}, NotBefore: start, NotAfter: end,
	})
	pair, err := loadServerCertificate(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	pair.Leaf = nil
	for _, tc := range []struct {
		at    time.Time
		valid bool
	}{
		{start.Add(-time.Nanosecond), false}, {start, true}, {end, true}, {end.Add(time.Nanosecond), false},
	} {
		err := checkServerCertificate(pair, "https://[::1]:8443", tc.at)
		if (err == nil) != tc.valid {
			t.Fatalf("unexpected result at %v: %v", tc.at, err)
		}
	}
}
