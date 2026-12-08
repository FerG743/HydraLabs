package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A case needs every service with no pages, and the services of the pages it names; one that does not
// answer makes the run env-down before anything runs.
func TestPreflightChecksWhatTheCaseNeeds(t *testing.T) {
	home := t.TempDir()
	c := Config{Home: home, Out: t.TempDir(), PortalURL: "http://127.0.0.1:3000", Services: []Service{
		{Name: "cashier", Addr: "172.16.200.140:3080", Pages: []string{"/cobro_ordenes"}},
		{Name: "orders", Addr: "http://127.0.0.1:8001/api", Pages: []string{"/Generacion_Ordenes_BT"}},
		{Name: "auth", Addr: "https://sso.example"},
	}}
	os.MkdirAll(filepath.Join(home, "cases"), 0o755)
	os.WriteFile(filepath.Join(home, "cases", "PQA-1.md"), []byte("1. Navigate to `/Cobro_Ordenes`.\n"), 0o644)

	var dialed []string
	down := map[string]bool{"172.16.200.140:3080": true}
	dial = func(addr string) error {
		dialed = append(dialed, addr)
		if down[addr] {
			return errors.New("i/o timeout")
		}
		return nil
	}
	defer func() { dial = dialTCP }()

	got := c.preflight("PQA-1")
	want := []string{"172.16.200.140:3080", "sso.example:443"} // not the orders backend: the case names none of its pages
	if len(dialed) != len(want) {
		t.Fatalf("dialed %v, want %v", dialed, want)
	}
	for i := range want {
		if dialed[i] != want[i] {
			t.Fatalf("dialed %v, want %v", dialed, want)
		}
	}
	if len(got) != 1 || got[0] != "cashier (172.16.200.140:3080) does not answer: i/o timeout" {
		t.Fatalf("down: %q", got)
	}
	down = map[string]bool{}
	if got := c.preflight("PQA-1"); len(got) != 0 {
		t.Fatalf("everything answers, yet: %q", got)
	}
}
