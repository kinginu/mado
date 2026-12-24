package vwtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Image is the Vaultwarden image the integration test was verified with, pinned by
// digest (the multi-arch index of tag 1.37.5).
const Image = "vaultwarden/server@sha256:4fe17f415f90087377d37c755e0ea3cf189dcc6794e49cdd2a9adbb4937d9e1f"

// Server is one Vaultwarden container on a loopback port with throwaway data.
type Server struct {
	URL       string // https://127.0.0.1:<port>
	Container string
	Dir       string // data, certificates
	CAFile    string // the throwaway CA, for NODE_EXTRA_CA_CERTS
	Port      int
	client    *http.Client
}

// DockerAvailable reports whether the docker CLI can reach a daemon.
func DockerAvailable() error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("docker is not installed")
	}
	out, err := exec.Command("docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker daemon not reachable: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// ImagePresent reports whether the pinned image is in the local store (no pull).
func ImagePresent(image string) bool {
	return exec.Command("docker", "image", "inspect", image).Run() == nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Start runs a fresh server in dir with signups allowed and HTTPS from a new CA.
func Start(ctx context.Context, dir, image, name string) (*Server, error) {
	s := &Server{Dir: dir, Container: name}
	for _, d := range []string{filepath.Join(dir, "data"), filepath.Join(dir, "tls")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	pool, err := makeCerts(filepath.Join(dir, "tls"))
	if err != nil {
		return nil, err
	}
	s.CAFile = filepath.Join(dir, "tls", "ca.pem")
	if s.Port, err = freePort(); err != nil {
		return nil, err
	}
	s.URL = "https://127.0.0.1:" + strconv.Itoa(s.Port)
	s.client = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	args := []string{"run", "-d", "--name", name, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-p", "127.0.0.1:" + strconv.Itoa(s.Port) + ":8443",
		"-v", filepath.Join(dir, "data") + ":/data", "-v", filepath.Join(dir, "tls") + ":/tls:ro",
		"-e", "ROCKET_PORT=8443", "-e", `ROCKET_TLS={certs="/tls/cert.pem",key="/tls/key.pem"}`,
		"-e", "DOMAIN=" + s.URL, "-e", "SIGNUPS_ALLOWED=true", "-e", "SIGNUPS_VERIFY=false",
		"-e", "INVITATIONS_ALLOWED=true", "-e", "LOGIN_RATELIMIT_MAX_BURST=1000", "-e", "LOGIN_RATELIMIT_SECONDS=1",
		"-e", "ADMIN_RATELIMIT_MAX_BURST=1000", "-e", "IP_HEADER=none", "-e", "LOG_LEVEL=warn",
		image}
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("docker run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if err := s.waitAlive(ctx, 60*time.Second); err != nil {
		logs, _ := exec.Command("docker", "logs", "--tail", "30", name).CombinedOutput()
		s.Remove()
		return nil, fmt.Errorf("%v; logs:\n%s", err, logs)
	}
	return s, nil
}

func (s *Server) waitAlive(ctx context.Context, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if res, err := s.client.Get(s.URL + "/alive"); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return errors.New("vaultwarden did not come up")
}

// Stop stops the container (the server is unreachable) without removing it.
func (s *Server) Stop() error { return exec.Command("docker", "stop", "-t", "2", s.Container).Run() }

// Resume starts a stopped container again and waits for it.
func (s *Server) Resume(ctx context.Context) error {
	if err := exec.Command("docker", "start", s.Container).Run(); err != nil {
		return err
	}
	return s.waitAlive(ctx, 60*time.Second)
}

// Attach uses a server that is already running (plain http on loopback, or https with
// a CA the system trusts); nothing is started or removed.
func Attach(url string) *Server {
	return &Server{URL: strings.TrimRight(url, "/"), client: &http.Client{Timeout: 60 * time.Second}}
}

// Remove deletes the container (its data stays under Dir for the caller to remove).
func (s *Server) Remove() { _ = exec.Command("docker", "rm", "-f", s.Container).Run() }

// makeCerts writes a throwaway CA and a server certificate for 127.0.0.1 and localhost.
func makeCerts(dir string) (*x509.CertPool, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caT := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mado vwtest throwaway CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(7 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caT, caT, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leafT := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(7 * 24 * time.Hour), DNSNames: []string{"localhost"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafT, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	write := func(name, typ string, der []byte, mode os.FileMode) error {
		return os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
	}
	if err := write("ca.pem", "CERTIFICATE", caDER, 0o644); err != nil {
		return nil, err
	}
	if err := write("cert.pem", "CERTIFICATE", leafDER, 0o644); err != nil {
		return nil, err
	}
	if err := write("key.pem", "PRIVATE KEY", keyDER, 0o600); err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return pool, nil
}
