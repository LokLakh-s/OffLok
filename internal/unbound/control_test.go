package unbound

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeControl plays Unbound's remote control as remote.c sets it up: the server certificate is also the only
// authority for clients, and a client must show a certificate.
func fakeControl(t *testing.T, dir string, answer func(cmd string) string) netip.AddrPort {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, ServerCertFile), filepath.Join(dir, ServerKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	pemData, _ := os.ReadFile(filepath.Join(dir, ServerCertFile))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemData)
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadString('\n')
				if err != nil {
					return
				}
				cmd, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "UBCT1 ")
				if !ok {
					return
				}
				_, _ = c.Write([]byte(answer(cmd)))
			}(c)
		}
	}()
	return netip.MustParseAddrPort(l.Addr().String())
}

func TestControlTalksToUnbound(t *testing.T) {
	dir := t.TempDir()
	cfg, err := ControlKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	addr := fakeControl(t, dir, func(cmd string) string {
		got = append(got, cmd)
		switch cmd {
		case "reload_keep_cache":
			return "error unknown command 'reload_keep_cache'\n"
		case "flush_zone lan.":
			return "error something broke\n"
		}
		return "ok\n"
	})
	c := &Control{Addr: addr, TLS: cfg}
	if out, err := c.Do(context.Background(), "reload"); err != nil || out != "ok\n" {
		t.Fatalf("reload: %q, %v", out, err)
	}
	if _, err := c.Do(context.Background(), "reload_keep_cache"); !errors.Is(err, ErrUnknownCommand) {
		t.Fatalf("an old Unbound's unknown command: %v", err)
	}
	if _, err := c.Do(context.Background(), "flush_zone lan."); err == nil || errors.Is(err, ErrUnknownCommand) {
		t.Fatalf("an error answer: %v", err)
	}
	if strings.Join(got, ",") != "reload,reload_keep_cache,flush_zone lan." {
		t.Fatalf("commands: %v", got)
	}
}

// Without the client key, nobody gets in: the server key signs clients, so it is as secret.
func TestControlRefusesClientsWithoutTheKey(t *testing.T) {
	dir := t.TempDir()
	if _, err := ControlKeys(dir); err != nil {
		t.Fatal(err)
	}
	addr := fakeControl(t, dir, func(string) string { return "ok\n" })
	other := t.TempDir()
	stranger, err := ControlKeys(other) // a client certificate of its own making
	if err != nil {
		t.Fatal(err)
	}
	stranger.RootCAs = nil
	stranger.InsecureSkipVerify = true
	if out, err := (&Control{Addr: addr, TLS: stranger}).Do(context.Background(), "stop"); err == nil && out != "" {
		t.Fatalf("a stranger's certificate was taken: %q", out)
	}
}

// Keys that no longer go together (one replaced, one lost) are made again, both.
func TestControlKeysRemadeWhenTheyNoLongerMatch(t *testing.T) {
	dir := t.TempDir()
	if _, err := ControlKeys(dir); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(dir, ServerCertFile))
	if _, err := ControlKeys(dir); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, ServerCertFile)); string(again) != string(first) {
		t.Fatal("keys that go together must be kept")
	}
	other := t.TempDir()
	if _, err := ControlKeys(other); err != nil {
		t.Fatal(err)
	}
	foreign, _ := os.ReadFile(filepath.Join(other, ClientCertFile))
	foreignKey, _ := os.ReadFile(filepath.Join(other, ClientKeyFile))
	_ = os.WriteFile(filepath.Join(dir, ClientCertFile), foreign, 0o600)
	_ = os.WriteFile(filepath.Join(dir, ClientKeyFile), foreignKey, 0o600)
	cfg, err := ControlKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, ServerCertFile)); string(again) == string(first) {
		t.Fatal("a client certificate the server did not sign must bring new keys")
	}
	addr := fakeControl(t, dir, func(string) string { return "ok\n" })
	if _, err := (&Control{Addr: addr, TLS: cfg}).Do(context.Background(), "status"); err != nil {
		t.Fatalf("the new keys: %v", err)
	}
	_ = os.Remove(filepath.Join(dir, ServerKeyFile))
	if _, err := ControlKeys(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ServerKeyFile)); err != nil {
		t.Fatal("a lost server key must be made again")
	}
}
