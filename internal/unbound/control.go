package unbound

import (
	"bufio"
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
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Unbound's remote control lets offlokd reload it in place, its cache kept, where a restart would empty it (and
// where Windows, with no SIGHUP, could only restart it). It listens on 127.0.0.1 over TLS, both ends with a
// certificate, as unbound-control-setup makes them: a self-signed server certificate, which Unbound also takes as
// the authority for clients, and a client certificate it signed. The server's key can sign clients, so it is a
// secret as much as the client's: both stay in a folder only root (SYSTEM and the administrators on Windows) and
// Unbound's own account may read.

// Control file names, in the control folder.
const (
	ServerKeyFile  = "unbound_server.key"
	ServerCertFile = "unbound_server.pem"
	ClientKeyFile  = "unbound_control.key"
	ClientCertFile = "unbound_control.pem"
)

const (
	serverName   = "unbound"
	clientName   = "unbound-control"
	certValidity = 20 * 365 * 24 * time.Hour // unbound-control-setup's 7200 days, about
	controlWait  = 5 * time.Second
)

// Control talks to one Unbound's remote control.
type Control struct {
	Addr netip.AddrPort
	TLS  *tls.Config
}

// ErrUnknownCommand is an Unbound too old for the command (reload_keep_cache came with 1.17.1).
var ErrUnknownCommand = errors.New("unbound does not know this command")

// Do sends one command and returns Unbound's answer. An answer starting with "error" is an error.
func (c *Control) Do(ctx context.Context, cmd string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, controlWait)
	defer cancel()
	d := tls.Dialer{Config: c.TLS}
	conn, err := d.DialContext(ctx, "tcp", c.Addr.String())
	if err != nil {
		return "", fmt.Errorf("unbound's remote control: %w", err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if _, err := io.WriteString(conn, "UBCT1 "+cmd+"\n"); err != nil {
		return "", fmt.Errorf("unbound's remote control: %w", err)
	}
	out, err := io.ReadAll(bufio.NewReader(conn))
	if err != nil && len(out) == 0 {
		return "", fmt.Errorf("unbound's remote control: %w", err)
	}
	answer := string(out)
	if first, _, _ := strings.Cut(answer, "\n"); strings.HasPrefix(first, "error") {
		if strings.Contains(first, "unknown command") {
			return answer, ErrUnknownCommand
		}
		return answer, fmt.Errorf("unbound: %s", first)
	}
	return answer, nil
}

// ControlKeys makes sure dir holds a server key and certificate and a client key and certificate that go
// together, making new ones when one is missing, unreadable, about to expire or not signed by the server; and
// returns the client's TLS configuration. dir must exist and be private (see the package's note above).
func ControlKeys(dir string) (*tls.Config, error) {
	if cfg, err := loadControlKeys(dir); err == nil {
		return cfg, nil
	}
	if err := makeControlKeys(dir); err != nil {
		return nil, err
	}
	return loadControlKeys(dir)
}

func loadControlKeys(dir string) (*tls.Config, error) {
	serverPEM, err := os.ReadFile(filepath.Join(dir, ServerCertFile))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, ServerKeyFile)); err != nil {
		return nil, err
	}
	server, err := parseCert(serverPEM)
	if err != nil {
		return nil, err
	}
	client, err := tls.LoadX509KeyPair(filepath.Join(dir, ClientCertFile), filepath.Join(dir, ClientKeyFile))
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(client.Certificate[0])
	if err != nil {
		return nil, err
	}
	soon := time.Now().Add(30 * 24 * time.Hour)
	if server.NotAfter.Before(soon) || leaf.NotAfter.Before(soon) {
		return nil, errors.New("control certificates about to expire")
	}
	if err := leaf.CheckSignatureFrom(server); err != nil {
		return nil, fmt.Errorf("the client certificate is not the server's: %w", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(server)
	return &tls.Config{
		Certificates: []tls.Certificate{client},
		RootCAs:      pool,
		ServerName:   serverName,
		MinVersion:   tls.VersionTLS12,
	}, nil
}

func parseCert(data []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("no certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

// makeControlKeys writes a new pair of keys and certificates, as unbound-control-setup does, ECDSA P-256 instead of
// RSA. The keys are written first and the certificates last, each atomically: a half-written set fails to load and
// is made again.
func makeControlKeys(dir string) error {
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now().Add(-time.Hour) // a clock a little behind still takes them
	serverTmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: serverName},
		DNSNames:              []string{serverName},
		NotBefore:             now,
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTmpl, serverTmpl, &serverKey.PublicKey, serverKey)
	if err != nil {
		return err
	}
	server, err := x509.ParseCertificate(serverDER)
	if err != nil {
		return err
	}
	clientTmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: clientName},
		DNSNames:              []string{clientName},
		NotBefore:             now,
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTmpl, server, &clientKey.PublicKey, serverKey)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		typ  string
		key  *ecdsa.PrivateKey
		der  []byte
	}{
		{ServerKeyFile, "PRIVATE KEY", serverKey, nil},
		{ClientKeyFile, "PRIVATE KEY", clientKey, nil},
		{ServerCertFile, "CERTIFICATE", nil, serverDER},
		{ClientCertFile, "CERTIFICATE", nil, clientDER},
	} {
		der := f.der
		if f.key != nil {
			if der, err = x509.MarshalPKCS8PrivateKey(f.key); err != nil {
				return err
			}
		}
		if err := writePrivate(filepath.Join(dir, f.name), pem.EncodeToMemory(&pem.Block{Type: f.typ, Bytes: der})); err != nil {
			return err
		}
	}
	return nil
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 63))
	return n
}

// writePrivate writes a file only its owner may read, atomically (on Windows, the folder's permissions decide).
func writePrivate(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ControlPortFree reports whether a TCP port on 127.0.0.1 is free for Unbound's remote control.
func ControlPortFree(port uint16) bool {
	l, err := net.Listen("tcp", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String())
	if err != nil {
		return false
	}
	l.Close()
	return true
}
