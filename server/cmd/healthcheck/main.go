// Command healthcheck probes the local HTTPS liveness endpoint using an
// operator-supplied trust anchor. It never follows redirects or uses a proxy.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

const maxCABytes = 1 << 20

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "healthcheck: expected an HTTPS origin and CA file")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	ca, err := readCA(os.Args[2])
	if err == nil {
		err = probe(ctx, os.Args[1], ca, "127.0.0.1:8443")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck: local liveness check failed")
		os.Exit(1)
	}
}

func readCA(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxCABytes+1))
	if err != nil || len(data) == 0 || len(data) > maxCABytes {
		return nil, errors.New("invalid CA file")
	}
	return data, nil
}

func probe(ctx context.Context, origin string, ca []byte, target string) error {
	if ctx == nil {
		return errors.New("missing context")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("invalid HTTPS origin")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return errors.New("invalid CA certificate")
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", target)
		},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	u.Path = "/api/v1/health/live"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("liveness endpoint did not succeed")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	if err != nil || len(body) > 1024 {
		return errors.New("invalid liveness response")
	}
	var value struct {
		Status string `json:"status"`
	}
	if err = json.Unmarshal(body, &value); err != nil || value.Status != "ok" {
		return errors.New("invalid liveness response")
	}
	return nil
}
