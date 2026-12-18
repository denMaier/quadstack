package main

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// basePage is a page of text, tables and buttons laid out top to bottom
type basePage struct {
	*tview.Flex
	ring []tview.Primitive
}

func newBasePage() *basePage {
	return &basePage{Flex: tview.NewFlex().SetDirection(tview.FlexRow)}
}

func (p *basePage) focusables() []tview.Primitive { return p.ring }
func (p *basePage) update()                       {}
func (p *basePage) destroy()                      {}

func newNotePage(msg string) page {
	p := newBasePage()
	p.AddItem(text(th.tMuted+esc(msg)+"[-]"), 0, 1, false)
	return p
}

func heading(s string) *tview.TextView { return text("[::b]" + esc(s) + "[::-]") }

// table is a panel with a table, like the web UI's tables
func table() *tview.Table { return card(newTable(true, false).SetFixed(1, 0), "") }

func header(tb *tview.Table, cols ...string) {
	for c, h := range cols {
		tb.SetCell(0, c, tview.NewTableCell(th.tMuted+h+"[-]").SetSelectable(false))
	}
}

// action is a clickable table cell
func action(label string, color tcell.Color, do func()) *tview.TableCell {
	return tview.NewTableCell(label).SetTextColor(color).SetClickedFunc(func() bool { do(); return true })
}

func localTime(s string) string {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Local().Format("2006-01-02 15:04")
		}
	}
	return s
}

func size(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

/* The start page: App.svelte's overview, AutoUpdate.svelte and DeletedFiles.svelte */

type overviewPage struct {
	*basePage
	t        *tui
	stats    *tview.Flex
	timer    *AutoUpdateTimer
	timerErr string
	timerAct string
	busy     bool
	toggle   *tview.Button
	updates  *panelBox
	updText  *tview.TextView
	about    *tview.TextView
	deleted  []DeletedFile
	delErr   string
	delTable *tview.Table
	delHead  *tview.TextView
	stop     chan struct{}
}

func newOverviewPage(t *tui) *overviewPage {
	p := &overviewPage{basePage: newBasePage(), t: t, stop: make(chan struct{})}
	p.stats = tview.NewFlex()
	p.toggle = button("Off", btnNormal, p.change)
	p.updText = text("")
	p.updates = panel("")
	p.updates.SetBorderPadding(0, 0, 2, 2)
	p.updates.AddItem(row(p.toggle, text("[::b]Scheduled updates[::-]")), 1, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(p.updText, 0, 1, false)
	p.about = text("")
	p.delHead = heading("Deleted files")
	p.delTable = table()
	p.delTable.SetSelectedFunc(func(r, _ int) {
		if r > 0 && r <= len(p.deleted) {
			f := p.deleted[r-1]
			t.choose(f.Path, []string{"Restore", "Forget", "Cancel"}, func(i int) {
				switch i {
				case 0:
					p.restore(f)
				case 1:
					p.forget(f)
				}
			})
		}
	})
	p.AddItem(heading("Stacks"), 1, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(p.stats, 3, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(p.updates, 10, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(p.about, 4, 0, false).
		AddItem(p.delHead, 0, 0, false).
		AddItem(p.delTable, 0, 0, false).
		AddItem(nil, 0, 1, false)
	p.ring = []tview.Primitive{p.toggle, p.delTable}
	p.update()
	p.loadTimer()
	p.loadDeleted()
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-tick.C:
				t.app.QueueUpdateDraw(func() {
					if !p.busy {
						p.loadTimer()
					}
				})
			}
		}
	}()
	return p
}

// Draw fits the panels to their text at the current width
func (p *overviewPage) Draw(screen tcell.Screen) {
	_, _, w, _ := p.GetInnerRect()
	p.ResizeItem(p.updates, lines(p.updText.GetText(false), max(w-6, 20))+4, 0)
	p.ResizeItem(p.about, lines(p.about.GetText(false), max(w, 20)), 0)
	p.Flex.Draw(screen)
}

func (p *overviewPage) destroy() { close(p.stop) }

func (p *overviewPage) update() {
	count := map[string]int{}
	for _, s := range p.t.stacks {
		count[s.State]++
	}
	// One panel per count, as in the web UI
	for i := 0; i < p.stats.GetItemCount(); i++ {
		delete(cards, p.stats.GetItem(i))
	}
	p.stats.Clear()
	stat := func(state, label string, n int) {
		s := fmt.Sprintf("%s [::b]%d[::-] %s", dot(state), n, label)
		p.stats.AddItem(card(text(s), ""), tview.TaggedStringWidth(s)+4, 0, false).AddItem(nil, 1, 0, false)
	}
	stat("running", "running", count["running"])
	stat("partial", "partly running", count["partial"])
	stat("failed", "failed", count["failed"])
	stat("stopped", "stopped", count["stopped"])
	if n := count["busy"]; n > 0 {
		stat("busy", "changing", n)
	}
	if n := count["unknown"]; n > 0 {
		stat("unknown", "unknown", n)
	}
	me := p.t.me
	about := ""
	if me.Version != "" {
		about = muted("Quadstack "+esc(me.Version)+", managing ") + esc(me.QuadletDir) + muted(" on ") + "[::b]" + esc(me.Host) + "[::-]" + muted(".")
		if !me.Validation {
			about += "\n" + muted("Podman's quadlet generator was not found, so files are saved without validation.")
		}
		about += "\n\n"
	}
	about += muted("A stack is a folder in the Quadlet directory, or a top-level .pod together with the containers that set Pod= to it. Every other top-level unit is a stack of its own. Top-level networks and volumes are shared; see Networks & Volumes.")
	p.about.SetText(about)
	p.renderTimer()
}

func (p *overviewPage) pending() bool {
	return p.busy || slices.ContainsFunc(p.t.ops, func(op Operation) bool {
		return isActive(op) && slices.ContainsFunc(op.Steps, func(s OperationStep) bool { return s.Unit == autoUpdateTimerUnit })
	})
}

func (p *overviewPage) on() bool { return p.timer != nil && p.timer.On() }

func (p *overviewPage) label() string {
	if p.timerErr != "" || p.timer == nil {
		return "Unknown"
	}
	return p.timer.Label()
}

func (p *overviewPage) renderTimer() {
	// The switch shows the timer's state, as the web UI's switch and badge do
	label := "○ " + p.label()
	if p.on() {
		label = "● " + p.label()
	}
	if p.pending() {
		label = "Changing…"
	}
	setLabel(p.toggle, label)
	p.toggle.SetDisabled(p.pending() || p.timerErr != "" || p.timer == nil || p.timer.Load != "loaded")
	var b strings.Builder
	b.WriteString(th.tMuted + "Podman updates and restarts this account's running containers that opt in, including containers outside Quadstack. Enabling may run an overdue update immediately.[-]\n")
	if tm := p.timer; tm != nil && tm.Load == "loaded" {
		schedule := strings.Join(tm.Schedule, ", ")
		if schedule == "" {
			schedule = "Custom timer"
		}
		if tm.RandomizedDelay > 0 {
			schedule += fmt.Sprintf(" "+th.tMuted+"(+ up to %d min delay)[-]", (tm.RandomizedDelay+59)/60)
		}
		next := "Not scheduled"
		if tm.NextRun != nil {
			next = tm.NextRun.Local().Format("2006-01-02 15:04")
		} else if tm.Active == "active" {
			next = "Unavailable"
		}
		last := "No result available"
		if tm.Running {
			last = "Running…"
		} else if tm.LastRun != nil {
			last = tm.LastRun.Local().Format("2006-01-02 15:04") + " · " + firstNonEmpty(tm.LastResult, "Unknown result")
		}
		fmt.Fprintf(&b, "\n%s   %s\n%s   %s\n%s   %s\n\n", muted("Schedule"), schedule, muted("Next run"), next, muted("Last run"), esc(last))
	} else if tm != nil {
		fmt.Fprintf(&b, th.tMuted+"Podman's user timer is %s. Check that the Podman systemd user units are installed and the timer is not masked.[-]\n", firstNonEmpty(tm.Load, "unavailable"))
	}
	b.WriteString(th.tMuted + "Participation appears on each stack. Change AutoUpdate= in its Quadlet files and deploy to change it. Turning this off stops future timer runs; an update already running continues.[-]")
	for _, e := range []string{p.timerErr, p.timerAct} {
		if e != "" {
			b.WriteString("\n" + th.tBad + esc(e) + "[-]")
		}
	}
	p.updText.SetText(b.String())
}

func (p *overviewPage) loadTimer() {
	var tm AutoUpdateTimer
	p.t.async(func() error {
		return p.t.api.call(http.MethodGet, "/api/auto-update", nil, &tm)
	}, func(err error) {
		if err != nil {
			p.timer, p.timerErr = nil, err.Error()
		} else {
			p.timer, p.timerErr = &tm, ""
		}
		p.renderTimer()
	})
}

func (p *overviewPage) change() {
	enabled := !p.on()
	p.busy, p.timerAct = true, ""
	p.renderTimer()
	p.t.kick()
	p.t.async(func() error {
		_, err := p.t.api.tracked(http.MethodPut, "/api/auto-update", map[string]bool{"enabled": enabled})
		return err
	}, func(err error) {
		if err != nil {
			p.timerAct = err.Error()
		}
		p.busy = false
		p.loadTimer()
	})
}

func (p *overviewPage) loadDeleted() {
	var ds []DeletedFile
	p.t.async(func() error {
		return p.t.api.call(http.MethodGet, "/api/history/deleted", nil, &ds)
	}, func(err error) {
		p.deleted, p.delErr = ds, ""
		if err != nil {
			p.delErr = err.Error()
		}
		p.renderDeleted()
	})
}

func (p *overviewPage) renderDeleted() {
	tb := p.delTable
	tb.Clear()
	if len(p.deleted) == 0 && p.delErr == "" {
		p.ResizeItem(p.delHead, 0, 0)
		p.ResizeItem(tb, 0, 0)
		return
	}
	head := "[::b]Deleted files[::-]"
	if p.delErr != "" {
		head += "  " + th.tBad + esc(p.delErr) + "[-]"
	}
	p.delHead.SetText(head)
	header(tb, "File", "Deleted", "Versions", "", "")
	for i, f := range p.deleted {
		r := i + 1
		f := f
		tb.SetCell(r, 0, tview.NewTableCell(esc(f.Path)).SetExpansion(1))
		tb.SetCell(r, 1, tview.NewTableCell(th.tMuted+f.Time.Local().Format("2006-01-02 15:04")+"[-]"))
		tb.SetCell(r, 2, tview.NewTableCell(fmt.Sprintf(th.tMuted+"%d[-]", f.Versions)))
		tb.SetCell(r, 3, action("Restore", th.accent, func() { p.restore(f) }))
		tb.SetCell(r, 4, action("Forget", th.bad, func() { p.forget(f) }))
	}
	p.ResizeItem(p.delHead, 2, 0)
	p.ResizeItem(tb, min(len(p.deleted), 12)+3, 0)
}

// restore recreates a deleted file from its last version, asking when Podman rejects it
func (p *overviewPage) restore(f DeletedFile) {
	t := p.t
	write := func(force bool) error {
		var r struct{ ApplyError string }
		err := t.api.call(http.MethodPost, "/api/history/restore", map[string]any{"path": f.Path, "force": force}, &r)
		if r.ApplyError != "" {
			t.ui(func() { t.warning = r.ApplyError })
		}
		return err
	}
	done := func(err error) {
		if err != nil {
			p.delErr = err.Error()
			p.renderDeleted()
			return
		}
		t.kick()
		p.loadDeleted()
		t.async(func() error { t.refresh(); return nil }, func(error) {
			for _, s := range t.stacks {
				if slices.ContainsFunc(s.Files, func(q *QFile) bool { return q.Path == f.Path }) {
					t.go_("/stack/" + s.ID)
					return
				}
			}
		})
	}
	t.async(func() error { return write(false) }, func(err error) {
		if v, ok := validationOf(err); ok {
			t.confirm("Podman's quadlet generator rejects the last version of "+f.Path+":\n\n"+v.Output+"\n\nRestore it anyway?", func() {
				t.async(func() error { return write(true) }, done)
			})
			return
		}
		done(err)
	})
}

func (p *overviewPage) forget(f DeletedFile) {
	p.t.confirm(fmt.Sprintf("Forget all %d saved version(s) of %s? They cannot be restored afterwards.", f.Versions, f.Path), func() {
		p.t.async(func() error {
			return p.t.api.call(http.MethodDelete, "/api/history?"+q("path", f.Path), nil, nil)
		}, func(err error) {
			if err != nil {
				p.delErr = err.Error()
			}
			p.loadDeleted()
		})
	})
}

/* Networks & Volumes: ResourcesView.svelte */

type resourcesPage struct {
	*basePage
	t        *tui
	networks []Network
	volumes  []Volume
	err      *message
	tables   map[string]*tview.Table
	rows     map[string][]resourceInfo
	others   map[string]*tview.TextView
}

func newResourcesPage(t *tui) *resourcesPage {
	p := &resourcesPage{basePage: newBasePage(), t: t, tables: map[string]*tview.Table{}, rows: map[string][]resourceInfo{}, others: map[string]*tview.TextView{}}
	p.err = newMessage(p.Flex, 4)
	p.AddItem(heading("Networks & Volumes"), 1, 0, false).
		AddItem(text(th.tMuted+"Network and volume files at the top of the Quadlet directory are shared: any stack can use them with Network=name.network or Volume=name.volume:/path, and systemd creates them when a unit that needs them starts. Files inside a stack folder belong to that stack. Choose a file to edit it.[-]"), 3, 0, false).
		AddItem(p.err, 0, 0, false)
	for _, kind := range []string{"network", "volume"} {
		kind := kind
		title := map[string]string{"network": "Networks", "volume": "Volumes"}[kind]
		newB := button("+ New "+kind, btnNormal, func() { p.create(kind) })
		tb := table()
		tb.SetSelectedFunc(func(r, _ int) {
			if r > 0 && r <= len(p.rows[kind]) {
				p.edit(p.rows[kind][r-1])
			}
		})
		p.tables[kind] = tb
		p.others[kind] = text("")
		p.AddItem(nil, 1, 0, false).
			AddItem(row(heading(title), newB), 1, 0, false).
			AddItem(tb, 0, 1, false).
			AddItem(p.others[kind], 2, 0, false)
		p.ring = append(p.ring, newB, tb)
	}
	p.update()
	t.async(func() error {
		var r struct {
			Networks []Network
			Volumes  []Volume
		}
		err := t.api.call(http.MethodGet, "/api/podman-resources", nil, &r)
		p.networks, p.volumes = r.Networks, r.Volumes
		return err
	}, func(err error) {
		if err != nil {
			p.err.set(th.tBad, err.Error())
		}
		p.update()
	})
	return p
}

func (p *resourcesPage) update() {
	stackName := func(id string) string {
		if s := p.t.stack(id); s != nil {
			return s.Name
		}
		return id
	}
	for _, kind := range []string{"network", "volume"} {
		tb := p.tables[kind]
		tb.Clear()
		header(tb, "Podman name", "File", "Used by", "State")
		p.rows[kind] = nil
		for _, r := range p.t.resources {
			if r.File.Kind != kind {
				continue
			}
			p.rows[kind] = append(p.rows[kind], r)
			i := len(p.rows[kind])
			file := th.tMuted + esc(r.File.Path) + "[-]"
			if r.Stack != "" {
				file += " " + th.tMuted + "(in " + esc(stackName(r.Stack)) + ")[-]"
			}
			for _, x := range p.t.resources {
				if x.File.Kind == "dropin" && strings.HasPrefix(x.File.Path, r.File.Path+".d/") {
					file += " " + th.tMuted + "+ " + esc(x.File.Path) + "[-]"
				}
			}
			var used []string
			for _, id := range r.UsedBy {
				used = append(used, stackName(id))
			}
			usedText := th.tMuted + "unused[-]"
			if len(used) > 0 {
				usedText = esc(strings.Join(used, ", "))
			}
			created := slices.ContainsFunc(p.networks, func(n Network) bool { return kind == "network" && n.Name == r.File.Name }) ||
				slices.ContainsFunc(p.volumes, func(v Volume) bool { return kind == "volume" && v.Name == r.File.Name })
			state := dot(unitBadge(r.State.Active)) + " not created yet"
			if created {
				state = dot("running") + " created"
			}
			tb.SetCell(i, 0, tview.NewTableCell(esc(r.File.Name)))
			tb.SetCell(i, 1, tview.NewTableCell(file).SetExpansion(1))
			tb.SetCell(i, 2, tview.NewTableCell(usedText))
			tb.SetCell(i, 3, tview.NewTableCell(state))
		}
		if len(p.rows[kind]) == 0 {
			tb.SetCell(1, 0, tview.NewTableCell(th.tMuted+"No "+kind+" files.[-]").SetSelectable(false))
		}
		var others []string
		if kind == "network" {
			for _, n := range p.networks {
				if !slices.ContainsFunc(p.t.resources, func(r resourceInfo) bool { return r.File.Kind == "network" && r.File.Name == n.Name }) {
					info := []string{n.Driver}
					for _, s := range n.Subnets {
						info = append(info, s.Subnet)
					}
					if n.Internal {
						info = append(info, "internal")
					}
					others = append(others, n.Name+" "+th.tMuted+esc(strings.Join(info, " · "))+"[-]")
				}
			}
		} else {
			for _, v := range p.volumes {
				if !slices.ContainsFunc(p.t.resources, func(r resourceInfo) bool { return r.File.Kind == "volume" && r.File.Name == v.Name }) {
					others = append(others, v.Name+" "+th.tMuted+esc(v.Driver)+"[-]")
				}
			}
		}
		o := ""
		if len(others) > 0 {
			o = th.tMuted + "Also in Podman, not defined by a Quadlet file:[-] " + strings.Join(others, ", ")
		}
		p.others[kind].SetText(o)
	}
}

var resourceNameRe = containerRe

func (p *resourcesPage) create(kind string) {
	p.t.prompt("Name of the new shared "+kind+":", "", func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if !resourceNameRe.MatchString(name) {
			p.t.alert("Use letters, digits, dot, dash or underscore.")
			return
		}
		path := name + "." + kind
		p.t.async(func() error {
			var r struct{ Content string }
			if err := p.t.api.call(http.MethodGet, "/api/template?"+q("kind", kind, "name", name), nil, &r); err != nil {
				return err
			}
			if err := p.t.createFile(path, r.Content); err != nil {
				return err
			}
			p.t.refresh()
			return nil
		}, func(err error) {
			if err != nil {
				p.err.set(th.tBad, err.Error())
				return
			}
			for _, r := range p.t.resources {
				if r.File.Path == path {
					p.edit(r)
				}
			}
		})
	})
}

// edit opens a resource's file in an editor over the page; the web UI opens it inline
func (p *resourcesPage) edit(r resourceInfo) {
	t := p.t
	file := r.File
	e := newFileEditor(t, file.Path, &file)
	var d *dialog
	closeB := button("Close", btnNormal, func() { d.close() })
	e.onChanged = func() { go t.refresh() }
	defer func() {
		closeDialog := d.close
		d.close = func() { t.leave(closeDialog) }
	}()
	e.onDeleted = func() { d.close(); go t.refresh() }
	e.onMoved = func(string) { d.close(); go t.refresh() }
	box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(e, 0, 1, true).AddItem(row(nil, closeB), 1, 0, false)
	boxed(box, file.Path)
	before := t.editor
	t.editor = e
	d = t.openDialog("editor", box, 0, 0, nil, func() { t.editor = before })
	d.ringFn = func() []tview.Primitive { return append(e.focusables(), closeB) }
	t.app.SetFocus(e.area)
}

/* Secrets: SecretsView.svelte */

type secretsPage struct {
	*basePage
	t   *tui
	err *message
	tb  *tview.Table
}

func newSecretsPage(t *tui) *secretsPage {
	p := &secretsPage{basePage: newBasePage(), t: t, tb: table()}
	p.err = newMessage(p.Flex, 4)
	newB := button("+ New secret", btnPrimary, func() { p.open("", false) })
	p.tb.SetSelectedFunc(func(r, _ int) {
		if r > 0 && r <= len(t.secrets) {
			s := t.secrets[r-1]
			if !s.Exists {
				p.open(s.Name, false)
				return
			}
			t.choose(s.Name, []string{"Replace value", "Delete", "Cancel"}, func(i int) {
				switch i {
				case 0:
					p.open(s.Name, true)
				case 1:
					p.remove(s.Name, len(s.UsedBy))
				}
			})
		}
	})
	p.AddItem(row(heading("Secrets"), newB), 1, 0, false).
		AddItem(text(th.tMuted+"Podman secrets for this account. Containers use them with Secret=name,type=env,target=VAR or as a read-only file with Secret=name,type=mount,target=/path. Values can be replaced but never read back. Running containers keep the old value until they restart.[-]"), 3, 0, false).
		AddItem(p.err, 0, 0, false).
		AddItem(p.tb, 0, 1, false)
	p.ring = []tview.Primitive{newB, p.tb}
	p.update()
	p.load()
	return p
}

func (p *secretsPage) load() {
	var ss []secretInfo
	p.t.async(func() error {
		return p.t.api.call(http.MethodGet, "/api/secrets", nil, &ss)
	}, func(err error) {
		if err != nil {
			p.err.set(th.tBad, err.Error())
			return
		}
		p.err.set("", "")
		p.t.secrets = ss
		p.update()
	})
}

func (p *secretsPage) update() {
	tb := p.tb
	tb.Clear()
	header(tb, "Name", "Used by", "Updated", "", "")
	for i, s := range p.t.secrets {
		r := i + 1
		s := s
		name := esc(s.Name)
		if !s.Exists {
			name += " " + th.tBad + "missing: referenced but not in Podman[-]"
		}
		var used []string
		for _, u := range s.UsedBy {
			target := u.Target
			if u.Type == "env" {
				target = "$" + target
			}
			used = append(used, esc(u.Path)+" "+th.tMuted+"as "+esc(target)+"[-]")
		}
		usedText := th.tMuted + "unused[-]"
		if len(used) > 0 {
			usedText = strings.Join(used, ", ")
		}
		tb.SetCell(r, 0, tview.NewTableCell(name))
		tb.SetCell(r, 1, tview.NewTableCell(usedText).SetExpansion(1))
		tb.SetCell(r, 2, tview.NewTableCell(th.tMuted+localTime(firstNonEmpty(s.Updated, s.Created))+"[-]"))
		if s.Exists {
			tb.SetCell(r, 3, action("Replace value", th.accent, func() { p.open(s.Name, true) }))
			tb.SetCell(r, 4, action("Delete", th.bad, func() { p.remove(s.Name, len(s.UsedBy)) }))
		} else {
			tb.SetCell(r, 3, action("Create", th.accent, func() { p.open(s.Name, false) }))
		}
	}
	if len(p.t.secrets) == 0 {
		tb.SetCell(1, 0, tview.NewTableCell(th.tMuted+"No secrets yet. Create one here, or use Secrets in a container's editor to move an Environment= value or a mounted key file into one.[-]").SetSelectable(false))
	}
}

// open asks for a secret's value; the value goes only into the local API request
func (p *secretsPage) open(name string, replace bool) {
	t := p.t
	var d *dialog
	value := ""
	errView := text("")
	form := tview.NewForm()
	if !replace {
		form.AddInputField("Name", name, 0, nil, func(s string) { name = s })
		form.GetFormItemByLabel("Name").(*tview.InputField).SetPlaceholder("e.g. sonarr-api-key")
	}
	form.AddTextArea("Value", "", 0, 6, maxSecretSize, func(s string) { value = s })
	form.AddButton("Cancel", func() { d.close() })
	label := "Create"
	title := "New secret"
	if replace {
		label, title = "Replace", `Replace "`+name+`"`
	}
	busy := false
	form.AddButton(label, func() {
		if busy {
			return
		}
		busy = true
		n := strings.TrimSpace(name)
		t.kick()
		t.async(func() error {
			_, err := t.api.tracked(http.MethodPost, "/api/secrets", map[string]any{"name": n, "value": value, "replace": replace})
			return err
		}, func(err error) {
			busy = false
			if err != nil {
				errView.SetText(th.tBad + esc(err.Error()) + "[-]")
				return
			}
			d.close()
			p.load()
		})
	})
	styleForm(form)
	box := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(form, 0, 1, true).
		AddItem(text(th.tMuted+"The value is visible while you type it here, as with the web UI's Show. It is never shown again.[-]"), 2, 0, false).
		AddItem(errView, 2, 0, false)
	boxed(box, title)
	d = t.openDialog("secret", box, 76, 20, nil, nil)
}

func (p *secretsPage) remove(name string, used int) {
	msg := `Delete the secret "` + name + `"? Its value cannot be recovered.`
	if used > 0 {
		msg = fmt.Sprintf(`"%s" is still referenced by %d file(s); those units will fail to start. Delete anyway?`, name, used)
	}
	p.t.confirm(msg, func() {
		p.t.kick()
		p.t.async(func() error {
			_, err := p.t.api.tracked(http.MethodDelete, "/api/secrets?"+q("name", name, "force", map[bool]string{true: "1", false: "0"}[used > 0]), nil)
			return err
		}, func(err error) {
			if err != nil {
				p.err.set(th.tBad, err.Error())
			}
			p.load()
		})
	})
}

/* Images: ImagesView.svelte */

type imagesPage struct {
	*basePage
	t      *tui
	images []Image
	head   *tview.TextView
	out    *tview.TextView
	tb     *tview.Table
	busy   bool
	dangle *tview.Button
	unused *tview.Button
}

func newImagesPage(t *tui) *imagesPage {
	p := &imagesPage{basePage: newBasePage(), t: t, head: text(""), out: text("").SetScrollable(true), tb: table()}
	p.dangle = button("Prune dangling", btnNormal, func() { p.prune(false) })
	p.unused = button("Prune unused", btnDanger, func() { p.prune(true) })
	p.AddItem(row(heading("Images"), p.head, p.dangle, p.unused), 1, 0, false).
		AddItem(p.out, 0, 0, false).
		AddItem(p.tb, 0, 1, false)
	p.ring = []tview.Primitive{p.dangle, p.unused, p.out, p.tb}
	p.load()
	return p
}

func (p *imagesPage) load() {
	var is []Image
	p.t.async(func() error {
		return p.t.api.call(http.MethodGet, "/api/images", nil, &is)
	}, func(err error) {
		if err != nil {
			p.setOut(th.tBad + esc(err.Error()) + "[-]")
		}
		sort.Slice(is, func(i, j int) bool { return is[i].Created > is[j].Created })
		p.images = is
		p.render()
	})
}

func (p *imagesPage) setOut(s string) {
	p.out.SetText(s)
	h := 0
	if s != "" {
		_, _, w, _ := p.GetInnerRect()
		h = min(lines(s, max(w, 40)), 8)
	}
	p.ResizeItem(p.out, h, 0)
}

func (p *imagesPage) render() {
	var total int64
	for _, i := range p.images {
		total += i.Size
	}
	p.head.SetText(fmt.Sprintf(th.tMuted+"%d images · %s[-]", len(p.images), size(total))).SetTextAlign(tview.AlignRight)
	p.dangle.SetDisabled(p.busy)
	p.unused.SetDisabled(p.busy)
	tb := p.tb
	tb.Clear()
	header(tb, "Image", "ID", "Size", "Created", "In use")
	for i, img := range p.images {
		names := "<none>"
		if len(img.Names) > 0 {
			names = strings.Join(img.Names, ", ")
		}
		inUse := ""
		if img.Containers > 0 {
			inUse = fmt.Sprint(img.Containers)
		}
		id := strings.TrimPrefix(img.ID, "sha256:")
		tb.SetCell(i+1, 0, tview.NewTableCell(esc(names)).SetExpansion(1))
		tb.SetCell(i+1, 1, tview.NewTableCell(th.tMuted+id[:min(12, len(id))]+"[-]"))
		tb.SetCell(i+1, 2, tview.NewTableCell(size(img.Size)))
		tb.SetCell(i+1, 3, tview.NewTableCell(time.Unix(img.Created, 0).Local().Format("2006-01-02")))
		tb.SetCell(i+1, 4, tview.NewTableCell(inUse))
	}
}

func (p *imagesPage) prune(all bool) {
	what := "dangling images"
	if all {
		what = "every image not used by a container"
	}
	p.t.confirm("Remove "+what+"?", func() {
		p.busy = true
		p.render()
		p.t.kick()
		var op Operation
		p.t.async(func() error {
			var err error
			op, err = p.t.api.tracked(http.MethodPost, "/api/images/prune", map[string]bool{"all": all})
			return err
		}, func(err error) {
			p.busy = false
			if err != nil {
				p.setOut(th.tBad + esc(err.Error()) + "[-]")
			} else {
				out := "Nothing to remove."
				if len(op.Steps) > 0 && op.Steps[0].Detail != "" {
					out = op.Steps[0].Detail
				}
				p.setOut(esc(out))
			}
			p.render()
			p.load()
		})
	})
}

/* AI access: shown, not changed */

type mcpPage struct {
	*basePage
	t  *tui
	tb *tview.Table
}

// The web service serves /mcp and keeps the grants in memory, so a grant changed here would not
// reach it, and could be overwritten by it. The page lists the grants and leaves changes to the web UI.
func newMCPPage(t *tui) *mcpPage {
	p := &mcpPage{basePage: newBasePage(), t: t, tb: table()}
	info := text("")
	p.AddItem(heading("AI access"), 1, 0, false).
		AddItem(info, 4, 0, false).
		AddItem(p.tb, 0, 1, false)
	p.ring = []tview.Primitive{p.tb}
	var r struct {
		Enabled  bool
		Endpoint string
		Grants   []Grant
	}
	t.async(func() error {
		return t.api.call(http.MethodGet, "/api/mcp", nil, &r)
	}, func(err error) {
		msg := th.tMuted + "AI clients reach Quadstack over MCP at the web service's [-]" + esc(r.Endpoint) + th.tMuted + ". Create, change and end grants in the web UI: the web service answers MCP calls and holds the grants, so changes made here would not reach it.[-]"
		if !r.Enabled {
			msg += "\n" + th.tWarn + "MCP access is turned off (QUADSTACK_MCP_MAX_HOURS=0).[-]"
		}
		if err != nil {
			msg += "\n" + th.tBad + esc(err.Error()) + "[-]"
		}
		info.SetText(msg)
		header(p.tb, "Grant", "State", "Ends", "Last used", "Permissions")
		for i, g := range r.Grants {
			state := dot("running") + " active"
			if !g.Active() {
				state = dot("stopped") + " ended"
			}
			last := th.tMuted + "never[-]"
			if g.LastUsed != nil {
				last = g.LastUsed.Local().Format("2006-01-02 15:04") + " " + th.tMuted + esc(g.LastFrom) + "[-]"
			}
			var perms []string
			for id, scopes := range g.Rules {
				perms = append(perms, id+" ("+strings.Join(scopes, ", ")+")")
			}
			sort.Strings(perms)
			p.tb.SetCell(i+1, 0, tview.NewTableCell(esc(g.Label)))
			p.tb.SetCell(i+1, 1, tview.NewTableCell(state))
			p.tb.SetCell(i+1, 2, tview.NewTableCell(g.Expires.Local().Format("2006-01-02 15:04")))
			p.tb.SetCell(i+1, 3, tview.NewTableCell(last))
			p.tb.SetCell(i+1, 4, tview.NewTableCell(th.tMuted+esc(strings.Join(perms, "; "))+"[-]").SetExpansion(1))
		}
		if len(r.Grants) == 0 {
			p.tb.SetCell(1, 0, tview.NewTableCell(th.tMuted+"No grants.[-]").SetSelectable(false))
		}
	})
	return p
}
