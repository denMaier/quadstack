package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestParsePodlet(t *testing.T) {
	files := parsePodlet("# web.container\n[Container]\nImage=nginx\n---\n\n# db.volume\n[Volume]\n---\n[Container]\n")
	if len(files) != 3 || files[0].Name != "web.container" || files[0].Content != "[Container]\nImage=nginx\n" ||
		files[1].Name != "db.volume" || files[2].Name != "imported-3.container" {
		t.Fatalf("%+v", files)
	}
}

func TestSecretCandidatesAndRefs(t *testing.T) {
	content := "[Container]\nImage=x\nEnvironment=API_KEY=abcdef123\nEnvironment=A=two words\nVolume=%h/keys/tls.key:/run/tls.key:ro\n\n[Service]\nRestart=always"
	envs, binds := secretCandidates("media/Jelly fin.container", content)
	if len(envs) != 1 || envs[0].Line != 2 || envs[0].Key != "API_KEY" || envs[0].Masked != "ab•••••••" || envs[0].Suggested != "jelly-fin-api_key" {
		t.Fatalf("envs: %+v", envs)
	}
	if len(binds) != 1 || binds[0].Source != "%h/keys/tls.key" || binds[0].Target != "/run/tls.key" || binds[0].Suggested != "jelly-fin-tls.key" {
		t.Fatalf("binds: %+v", binds)
	}
	got, err := withSecretRef(content, 2, "k", "env", "API_KEY")
	if err != nil || strings.Split(got, "\n")[2] != "Secret=k,type=env,target=API_KEY" {
		t.Fatalf("replace: %q %v", got, err)
	}
	got, _ = withSecretRef("[Container]\nImage=x\n\n[Service]\nRestart=always", -1, "s", "mount", "")
	if got != "[Container]\nImage=x\nSecret=s,type=mount\n\n[Service]\nRestart=always" {
		t.Fatalf("insert: %q", got)
	}
	if got, _ := withSecretRef("[Unit]", -1, "s", "env", "V"); got != "[Unit]\n\n[Container]\nSecret=s,type=env,target=V" {
		t.Fatalf("insert without [Container]: %q", got)
	}
	for _, bad := range [][3]string{{"-bad", "env", ""}, {"s", "file", ""}, {"s", "env", "A,uid=0"}} {
		if _, err := withSecretRef("", -1, bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestLabels(t *testing.T) {
	b, _ := json.Marshal(UnitState{Load: "loaded", Active: "activating", Sub: "start"})
	if string(b) != `{"load":"loaded","active":"activating","sub":"start","badge":"busy"}` {
		t.Fatal(string(b))
	}
	var back UnitState
	if json.Unmarshal(b, &back) != nil || back.Active != "activating" {
		t.Fatal("unit state does not round-trip")
	}
	for _, c := range []struct {
		tm    AutoUpdateTimer
		label string
		on    bool
	}{
		{AutoUpdateTimer{Load: "masked"}, "Masked", false},
		{AutoUpdateTimer{Load: "loaded", Active: "active", UnitFileState: "enabled", Enabled: true}, "On", true},
		{AutoUpdateTimer{Load: "loaded", Active: "active", UnitFileState: "enabled-runtime", Enabled: true}, "On until logout", true},
		{AutoUpdateTimer{Load: "loaded", Active: "inactive", Enabled: true}, "Enabled, stopped", true},
		{AutoUpdateTimer{Load: "loaded", Active: "inactive"}, "Off", false},
	} {
		var out struct {
			Label string
			On    bool
		}
		b, _ := json.Marshal(c.tm)
		if json.Unmarshal(b, &out); out.Label != c.label || out.On != c.on {
			t.Errorf("%+v: %s", c.tm, b)
		}
	}
}

// The web UI and the TUI get templates, candidates, rewrites and restores from the same handlers
func TestSharedEndpoints(t *testing.T) {
	s, _ := testServer(t)
	a := newLocalAPI(s)
	var kinds struct{ Kinds []string }
	if err := a.call(http.MethodGet, "/api/templates", nil, &kinds); err != nil || len(kinds.Kinds) != len(templateKinds) {
		t.Fatalf("kinds: %+v %v", kinds, err)
	}
	var tpl struct{ Content string }
	if err := a.call(http.MethodGet, "/api/template?"+q("kind", "container", "name", "web", "pod", "app.pod"), nil, &tpl); err != nil || !strings.Contains(tpl.Content, "\nPod=app.pod\n") {
		t.Fatalf("template: %q %v", tpl.Content, err)
	}
	for _, bad := range []string{q("kind", "service", "name", "x"), q("kind", "container", "name", "../x"), q("kind", "volume", "name", "x", "pod", "a\nb")} {
		if err := a.call(http.MethodGet, "/api/template?"+bad, nil, nil); err == nil {
			t.Errorf("template accepted %s", bad)
		}
	}

	var cands struct {
		Envs  []envCandidate
		Binds []bindCandidate
	}
	if err := a.call(http.MethodPost, "/api/secret-candidates", writeReq{Path: "w.container", Content: "Environment=K=v"}, &cands); err != nil || len(cands.Envs) != 1 || cands.Binds == nil {
		t.Fatalf("candidates: %+v %v", cands, err)
	}
	var ref struct{ Content string }
	if err := a.call(http.MethodPost, "/api/secret-ref", map[string]any{"content": "Environment=K=v", "line": 0, "name": "w-k", "type": "env", "target": "K"}, &ref); err != nil || ref.Content != "Secret=w-k,type=env,target=K" {
		t.Fatalf("ref: %+v %v", ref, err)
	}

	// Restore: the newest version comes back, checked like a new file
	if err := a.call(http.MethodPost, "/api/file", writeReq{Path: "web.container", Content: "[Container]\nImage=one\n"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.call(http.MethodPut, "/api/file", writeReq{Path: "web.container", Content: "[Container]\nImage=two\n"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.tracked(http.MethodDelete, "/api/file?"+q("path", "web.container", "stop", "0"), nil); err != nil {
		t.Fatal(err)
	}
	if err := a.call(http.MethodPost, "/api/history/restore", map[string]string{"path": "web.container"}, nil); err != nil {
		t.Fatal(err)
	}
	if content, _ := s.files.Read("web.container"); content != "[Container]\nImage=two\n" {
		t.Fatalf("restored %q", content)
	}
	if err := a.call(http.MethodPost, "/api/history/restore", map[string]string{"path": "web.container"}, nil); err == nil {
		t.Fatal("restore replaced an existing file")
	}
	if err := a.call(http.MethodPost, "/api/history/restore", map[string]string{"path": "never.container"}, nil); err == nil {
		t.Fatal("restored a file without history")
	}
}
