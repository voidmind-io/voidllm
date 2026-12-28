// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
	"syscall"

	"github.com/voidmind-io/voidllm/ner/internal/secretfile"
)

// maxPEMBytes is the largest accepted certificate or key file.
const maxPEMBytes = 1 << 20

// CheckTCPAddress reports whether address may be listened on. Without TLS only
// a loopback IP address is allowed; a host name does not count, because what
// it resolves to is not certain.
func CheckTCPAddress(address string, withTLS bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("listen address: %w", err)
	}
	if withTLS {
		return nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("listening without TLS is only allowed on a loopback IP address such as 127.0.0.1")
	}
	return nil
}

// ListenTCP listens on address. With a certificate and key file it speaks
// TLS 1.2 or newer and picks up changed files at the next handshake; open
// connections are not touched. A changed pair that cannot be loaded is logged
// and the previous one stays in use.
func ListenTCP(address, certFile, keyFile string, log *slog.Logger) (net.Listener, error) {
	withTLS := certFile != "" || keyFile != ""
	if withTLS && (certFile == "" || keyFile == "") {
		return nil, errors.New("TLS needs both a certificate and a key file")
	}
	if err := CheckTCPAddress(address, withTLS); err != nil {
		return nil, err
	}
	var reloader *certReloader
	if withTLS {
		reloader = &certReloader{certFile: certFile, keyFile: keyFile, log: log}
		if err := reloader.load(reloader.stamp()); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if !withTLS {
		return ln, nil
	}
	return tls.NewListener(ln, &tls.Config{
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"http/1.1"},
		GetCertificate: reloader.certificate,
	}), nil
}

// fileStamp tells whether a file changed. A mounted secret is replaced by
// moving a symlink, which changes the inode.
type fileStamp struct {
	ino   uint64
	size  int64
	mtime int64
}

func stampFile(path string) fileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	st := fileStamp{size: info.Size(), mtime: info.ModTime().UnixNano()}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		st.ino = uint64(sys.Ino) //nolint:unconvert // field width differs by platform
	}
	return st
}

type certReloader struct {
	certFile, keyFile string
	log               *slog.Logger

	mu   sync.Mutex
	cert *tls.Certificate
	// seen is the state of the files at the last load attempt.
	seen [2]fileStamp
}

func (c *certReloader) stamp() [2]fileStamp {
	return [2]fileStamp{stampFile(c.certFile), stampFile(c.keyFile)}
}

// load reads the pair and keeps it. The caller holds the mutex or owns c.
func (c *certReloader) load(stamp [2]fileStamp) error {
	c.seen = stamp
	certPEM, err := secretfile.Read(c.certFile, maxPEMBytes, secretfile.OwnerAny)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	keyPEM, err := secretfile.Read(c.keyFile, maxPEMBytes, secretfile.OwnerAny)
	if err != nil {
		return fmt.Errorf("certificate key: %w", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("load certificate pair: %w", err)
	}
	c.cert = &cert
	// Only a warning: a mounted Kubernetes secret has mode 0644 by default.
	if info, err := os.Stat(c.keyFile); err == nil && info.Mode().Perm()&0o004 != 0 {
		c.log.Warn("the TLS private key is readable by every user; restrict its mode, for a Kubernetes secret with defaultMode 0440",
			slog.String("file", c.keyFile))
	}
	return nil
}

func (c *certReloader) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.stamp(); now != c.seen {
		// The two files are not replaced together: a mismatch in between
		// keeps the old pair, and the second change loads the new one.
		if err := c.load(now); err != nil {
			c.log.Warn("changed certificate files are not usable, keeping the previous certificate", slog.String("error", err.Error()))
		} else {
			c.log.Info("certificate reloaded")
		}
	}
	return c.cert, nil
}
