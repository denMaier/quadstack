package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The terminal UI needs no sign-in settings and takes the managed paths from the service's file
func TestLoadLocalConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	for _, k := range append(localSettings, "QUADSTACK_OIDC_CLIENT_SECRET") {
		t.Setenv(k, "")
	}
	os.MkdirAll(filepath.Join(home, "config", "quadstack"), 0o700)
	envFile := "# comment\n" +
		"QUADSTACK_QUADLET_DIR=\"" + filepath.Join(home, "quadlets") + "\"\n" +
		"QUADSTACK_TERMINAL=false\n" +
		"QUADSTACK_OIDC_CLIENT_SECRET=do-not-load\n" +
		"QUADSTACK_PODMAN_SOCKET=/run/user/1/podman/podman.sock\n"
	os.WriteFile(filepath.Join(home, "config", "quadstack", "quadstack.env"), []byte(envFile), 0o600)
	t.Setenv("QUADSTACK_PODMAN_SOCKET", "/run/user/2/podman/podman.sock") // the environment wins

	c, err := LoadLocalConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.QuadletDir != filepath.Join(home, "quadlets") || c.Terminal || c.PodmanSocket != "/run/user/2/podman/podman.sock" {
		t.Fatalf("settings: %+v", c)
	}
	if c.ClientSecret != "" || os.Getenv("QUADSTACK_OIDC_CLIENT_SECRET") != "" {
		t.Fatal("the TUI read the OIDC client secret")
	}
	if _, err := os.Stat(c.QuadletDir); err != nil {
		t.Fatal("the Quadlet directory was not created:", err)
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "session.key")); err == nil {
		t.Fatal("the TUI created a session key")
	}
}

// The TUI reaches the web UI's handlers without a session, but not MCP changes or websockets
func TestLocalAPI(t *testing.T) {
	s, _ := testServer(t)
	a := newLocalAPI(s)
	var me meInfo
	if err := a.call(http.MethodGet, "/api/me", nil, &me); err != nil || me.QuadletDir != s.cfg.QuadletDir {
		t.Fatalf("me: %+v %v", me, err)
	}
	if err := a.call(http.MethodPost, "/api/file", writeReq{Path: "web.container", Content: "[Container]\nImage=x\n"}, nil); err != nil {
		t.Fatal(err)
	}
	var r struct{ Stacks []stackView }
	if err := a.call(http.MethodGet, "/api/stacks", nil, &r); err != nil || len(r.Stacks) != 1 || r.Stacks[0].Name != "web" {
		t.Fatalf("stacks: %+v %v", r, err)
	}
	err := a.call(http.MethodGet, "/api/file?"+q("path", "notes.txt"), nil, nil)
	if e, ok := err.(*apiError); !ok || e.status != http.StatusBadRequest {
		t.Fatalf("bad path: %v", err)
	}
	if err := a.call(http.MethodGet, "/api/mcp", nil, nil); err != nil {
		t.Fatal("listing grants:", err)
	}
	for _, target := range []string{"POST /api/mcp/grants", "DELETE /api/mcp/grants/x", "POST /api/mcp/grants/x/end", "GET /ws/logs", "GET /ws/exec"} {
		method, url, _ := strings.Cut(target, " ")
		if err := a.call(method, url, map[string]string{}, nil); err == nil {
			t.Errorf("%s is reachable from the TUI", target)
		}
	}
}

func TestRenderDiff(t *testing.T) {
	saved := "[Container]\nImage=a\nPort=1\n"
	if d := renderDiff(saved, saved); !strings.Contains(d, "same") {
		t.Fatalf("same: %q", d)
	}
	setTheme(8)
	d := renderDiff(saved, "[Container]\nImage=b\nPort=1\n")
	if !strings.Contains(d, th.tBad+"- Image=a[-]") || !strings.Contains(d, th.tOK+"+ Image=b[-]") || strings.Count(d, "[Container[]") != 1 {
		t.Fatalf("diff: %q", d)
	}
}

// Log lines cannot style the view they are shown in
func TestLineWriterEscapes(t *testing.T) {
	var out strings.Builder
	stopped := false
	w := &lineWriter{to: &out, stopped: func() error {
		if stopped {
			return os.ErrClosed
		}
		return nil
	}}
	w.Write([]byte("error [red"))
	w.Write([]byte("] here\nnext"))
	if out.String() != "error [red[] here\n" {
		t.Fatalf("%q", out.String())
	}
	stopped = true
	w.Write([]byte(" more\n"))
	w.flush()
	if out.String() != "error [red[] here\n" {
		t.Fatalf("written after stop: %q", out.String())
	}
}
