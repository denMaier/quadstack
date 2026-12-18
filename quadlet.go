package main

// Logic that both the web UI and the terminal UI need, kept here once and reached through
// the API: templates for new files, podlet's import output, the Secrets helper's line
// rewrites and the status labels shown next to units and the auto-update timer.

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// templateKinds are the kinds of file "+ File" offers, in the order shown
var templateKinds = []string{"container", "pod", "network", "volume", "image", "build", "kube", "env"}

var templateNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]*$`)

// quadletTemplate is the starting content of a new file; inPod names a pod file a new
// container joins
func quadletTemplate(kind, name, inPod string) string {
	switch kind {
	case "container":
		where := "PublishPort=8080:80\n"
		if inPod != "" {
			where = "Pod=" + inPod + "\n"
		}
		return "[Unit]\nDescription=" + name + "\n\n[Container]\nImage=docker.io/library/" + name + ":latest\nContainerName=" + name + "\n" + where +
			"Volume=%h/appdata/" + name + ":/config:Z\nEnvironment=TZ=Europe/Berlin\n\n[Service]\nRestart=always\n\n[Install]\nWantedBy=default.target\n"
	case "pod":
		return "[Unit]\nDescription=" + name + " pod\n\n[Pod]\nPodName=" + name + "\nPublishPort=8080:80\n\n[Install]\nWantedBy=default.target\n"
	case "network":
		return "[Network]\nNetworkName=" + name + "\n"
	case "volume":
		return "[Volume]\nVolumeName=" + name + "\n"
	case "image":
		return "[Image]\nImage=docker.io/library/" + name + ":latest\n"
	case "build":
		return "[Build]\nImageTag=localhost/" + name + ":latest\nSetWorkingDirectory=unit\n"
	case "kube":
		return "[Kube]\nYaml=" + name + ".yaml\n\n[Install]\nWantedBy=default.target\n"
	}
	return "# KEY=value\n"
}

/* Import */

var (
	podletPartRe = regexp.MustCompile(`(?m)^---\s*$`)
	podletNameRe = regexp.MustCompile(`^#\s*(\S+\.\w+)\s*\n`)
)

type importedFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// parsePodlet splits podlet's output: each file is "# name.ext" and its content, separated by "---"
func parsePodlet(out string) []importedFile {
	files := []importedFile{}
	for _, part := range podletPartRe.Split(out, -1) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if m := podletNameRe.FindStringSubmatch(part); m != nil {
			files = append(files, importedFile{m[1], part[len(m[0]):] + "\n"})
		} else {
			files = append(files, importedFile{fmt.Sprintf("imported-%d.container", len(files)+1), part + "\n"})
		}
	}
	return files
}

/* The Secrets helper: values in a .container file that can move into Podman secrets */

var (
	envLineRe  = regexp.MustCompile(`^\s*Environment=\s*"?([A-Za-z_][A-Za-z0-9_]*)=(.*?)"?\s*$`)
	bindLineRe = regexp.MustCompile(`^\s*Volume=\s*((?:/|%h)[^:]*):([^:]+)(?::(.*))?$`)
	nonNameRe  = regexp.MustCompile(`[^a-z0-9_.-]+`)
)

// envCandidate is an Environment=KEY=value line with a single assignment
type envCandidate struct {
	Line      int    `json:"line"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	Masked    string `json:"masked"`
	Suggested string `json:"suggested"` // a secret name for it
}

// bindCandidate is a Volume=source:target bind mount, which may be a single file such as a key
type bindCandidate struct {
	Line      int    `json:"line"`
	Source    string `json:"source"`
	Target    string `json:"target"`
	Suggested string `json:"suggested"`
}

func secretNameFor(s string) string {
	return strings.Trim(nonNameRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func maskValue(v string) string {
	if len(v) <= 4 {
		return "••••"
	}
	return v[:2] + strings.Repeat("•", min(8, len(v)-2))
}

func secretCandidates(filePath, content string) ([]envCandidate, []bindCandidate) {
	stem := strings.TrimSuffix(path.Base(filePath), path.Ext(filePath))
	envs, binds := []envCandidate{}, []bindCandidate{}
	for i, l := range strings.Split(content, "\n") {
		if m := envLineRe.FindStringSubmatch(l); m != nil && !strings.Contains(m[2], " ") {
			envs = append(envs, envCandidate{i, m[1], m[2], maskValue(m[2]), secretNameFor(stem + "-" + m[1])})
		}
		if m := bindLineRe.FindStringSubmatch(l); m != nil {
			binds = append(binds, bindCandidate{i, m[1], m[2], secretNameFor(stem + "-" + path.Base(m[1]))})
		}
	}
	return envs, binds
}

var secretTargetRe = regexp.MustCompile(`^[^,\s]*$`)

// withSecretRef puts a Secret= line into a file: in place of line, or at the end of the
// [Container] section when line is negative
func withSecretRef(content string, line int, name, typ, target string) (string, error) {
	if !secretNameRe.MatchString(name) || (typ != "env" && typ != "mount") || !secretTargetRe.MatchString(target) {
		return "", errors.New("use a valid secret name, the type env or mount, and a target without commas or spaces")
	}
	ref := "Secret=" + name + ",type=" + typ
	if target != "" {
		ref += ",target=" + target
	}
	ls := strings.Split(content, "\n")
	if line >= 0 {
		if line >= len(ls) {
			return "", errors.New("the file has no such line")
		}
		ls[line] = ref
		return strings.Join(ls, "\n"), nil
	}
	start := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "[Container]") })
	if start < 0 {
		return strings.Join(append(ls, "", "[Container]", ref), "\n"), nil
	}
	end := start + 1
	for end < len(ls) && !strings.HasPrefix(strings.TrimSpace(ls[end]), "[") {
		end++
	}
	for end > start+1 && strings.TrimSpace(ls[end-1]) == "" {
		end--
	}
	return strings.Join(slices.Concat(ls[:end], []string{ref}, ls[end:]), "\n"), nil
}

/* Labels */

// unitBadge turns systemd's unit state into the badge shown next to a unit
func unitBadge(active string) string {
	switch active {
	case "active":
		return "running"
	case "failed":
		return "failed"
	case "activating", "deactivating", "reloading":
		return "busy"
	case "inactive":
		return "stopped"
	}
	return "unknown"
}

func (u UnitState) MarshalJSON() ([]byte, error) {
	type plain UnitState
	return json.Marshal(struct {
		plain
		Badge string `json:"badge"`
	}{plain(u), unitBadge(u.Active)})
}

// On reports whether the switch for scheduled updates shows as on
func (tm AutoUpdateTimer) On() bool {
	return tm.Enabled || tm.Active == "active" || tm.Active == "activating"
}

// Label describes the timer's state next to the switch
func (tm AutoUpdateTimer) Label() string {
	switch {
	case tm.Load != "loaded":
		if tm.Load == "masked" {
			return "Masked"
		}
		return "Unavailable"
	case tm.Active == "failed":
		return "Failed"
	case tm.Active == "activating" || tm.Active == "deactivating":
		return "Changing"
	case tm.Active == "active":
		if tm.UnitFileState == "enabled" {
			return "On"
		}
		if tm.Enabled {
			return "On until logout"
		}
		return "Running, not enabled at login"
	case tm.Enabled:
		return "Enabled, stopped"
	}
	return "Off"
}

func (tm AutoUpdateTimer) MarshalJSON() ([]byte, error) {
	type plain AutoUpdateTimer
	return json.Marshal(struct {
		plain
		On    bool   `json:"on"`
		Label string `json:"label"`
	}{plain(tm), tm.On(), tm.Label()})
}
