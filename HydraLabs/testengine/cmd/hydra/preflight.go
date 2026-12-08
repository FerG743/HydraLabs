package main

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Before a test runs, the services it depends on must answer. When one does not (a VPN is off, a backend is down),
// the run is "env-down", not "failed": the app was never tested, so nothing is blamed on it, no model is asked to
// fix the test, and CI can tell an outage from a regression.

// Service is something outside the app that its pages call (a cashier host, an order backend), from the profile.
type Service struct {
	Name  string   `json:"name"`
	Addr  string   `json:"addr"`            // host:port, or a URL
	Pages []string `json:"pages,omitempty"` // the pages that need it; none = every case
}

// hostPort: "172.16.200.140:3080" as is; a URL becomes its host and port (80/443 by default).
func hostPort(addr string) string {
	if !strings.Contains(addr, "://") {
		return addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" {
		return addr
	}
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "https" {
		return u.Host + ":443"
	}
	return u.Host + ":80"
}

var dial = dialTCP // a variable so the tests need no network

func dialTCP(addr string) error {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err == nil {
		conn.Close()
	}
	return err
}

// needs: the services this case's text depends on — every service with no pages, and each one whose page the case
// names. The app itself is not here: a run that cannot reach it is already env-down (verifyRun).
func (c Config) needs(caseText string) []Service {
	var out []Service
	low := strings.ToLower(caseText)
	for _, s := range c.Services {
		hit := len(s.Pages) == 0
		for _, p := range s.Pages {
			hit = hit || strings.Contains(low, strings.ToLower(p))
		}
		if hit {
			out = append(out, s)
		}
	}
	return out
}

// preflight: what does not answer among the services the case needs ("" when all do).
func (c Config) preflight(key string) []string {
	text := ""
	for _, p := range []string{filepath.Join(c.localCaseDir(), key+".md"), filepath.Join(c.caseDir(), key+".case.json")} {
		if b, err := os.ReadFile(p); err == nil {
			text += string(b)
		}
	}
	var down []string
	for _, s := range c.needs(text) {
		if err := dial(hostPort(s.Addr)); err != nil {
			down = append(down, fmt.Sprintf("%s (%s) does not answer: %v", s.Name, s.Addr, err))
		}
	}
	return down
}
