package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const maxTLSPEMBytes = 1 << 20

var (
	errTLSKey  = errors.New("TLS private key must be a single-link regular file owned by the serving user, mode 0400 or 0600, at most 1 MiB")
	errTLSCert = errors.New("TLS certificate chain must be a readable regular PEM file of at most 1 MiB")
)

func loadServerCertificate(certPath, keyPath string) (tls.Certificate, error) {
	key, err := readTLSPEM(keyPath, true)
	defer clear(key)
	if err != nil {
		return tls.Certificate{}, errTLSKey
	}
	chain, err := readTLSPEM(certPath, false)
	if err != nil {
		return tls.Certificate{}, errTLSCert
	}
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return tls.Certificate{}, errors.New("invalid TLS certificate chain or mismatched private key")
	}
	return pair, nil
}

// Check the configured browser identity, not the bind address or request headers.
// Clients and the HTTPS health check must still verify the chain against their roots.
func checkServerCertificate(pair tls.Certificate, origin string, now time.Time) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return errors.New("direct TLS requires an HTTPS public origin")
	}
	leaf := pair.Leaf
	if leaf == nil {
		if len(pair.Certificate) == 0 {
			return errTLSCert
		}
		// Older TLS compatibility settings may omit the cached leaf.
		leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return errTLSCert
		}
	}
	if now.Before(leaf.NotBefore) {
		return errors.New("TLS certificate is not yet valid")
	}
	if now.After(leaf.NotAfter) {
		return errors.New("TLS certificate has expired")
	}
	if leaf.VerifyHostname(u.Hostname()) != nil {
		return errors.New("TLS certificate does not cover the public origin hostname or IP address")
	}
	return nil
}

// Keep renewal aliases usable, but parse only bytes from the descriptor we
// inspected. Reject a changed target rather than reopening a path for TLS.
func readTLSPEM(path string, private bool) (_ []byte, finalErr error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	var before unix.Stat_t
	if unix.Lstat(resolved, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Size < 1 || before.Size > maxTLSPEMBytes {
		return nil, errTLSCert
	}
	mode := before.Mode & 0o7777
	if private && (before.Nlink != 1 || before.Uid != uint32(os.Geteuid()) || mode != 0o400 && mode != 0o600) {
		return nil, errTLSKey
	}
	file, err := os.OpenFile(resolved, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { finalErr = errors.Join(finalErr, file.Close()) }()
	unchanged := func() bool {
		var opened, named unix.Stat_t
		return unix.Fstat(int(file.Fd()), &opened) == nil && unix.Stat(path, &named) == nil &&
			opened.Dev == before.Dev && opened.Ino == before.Ino && opened.Ctim == before.Ctim &&
			named.Dev == before.Dev && named.Ino == before.Ino && named.Ctim == before.Ctim
	}
	if !unchanged() {
		return nil, errTLSCert
	}
	data := make([]byte, before.Size)
	if _, err = io.ReadFull(file, data); err != nil || !unchanged() {
		clear(data)
		return nil, errTLSCert
	}
	return data, nil
}
