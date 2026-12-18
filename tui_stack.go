package main

import (
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

/* The stack page: StackView.svelte */

type stackPage struct {
	*tview.Flex
	t    *tui
	id   string
	st   stackView
	busy string
	err  string

	title                                 *tview.TextView
	start, restart, stop, updateB, remove *tview.Button
	status                                *message
	cols, left, right                     *tview.Flex
	tabs                                  *tview.Table
	tabPaths                              []string
	file                                  string
	editor                                *fileEditor
	editorBox                             *tview.Flex
	units                                 *unitsTable
	unitRows                              []string
	wiring                                *tview.TextView
	logsTitle                             *tview.TextView
	logs                                  *tview.TextView
	stackLogsB, reconnectB                *tview.Button
	logUnits                              []string
	stopLogs                              func()
}

func newStackPage(t *tui, st *stackView) *stackPage {
	p := &stackPage{t: t, id: st.ID, st: *st, stopLogs: func() {}}
	p.title = text("")
	p.start = button("Start", btnPrimary, func() { p.stackAction("start") })
	p.restart = button("Restart", btnNormal, func() { p.stackAction("restart") })
	p.stop = button("Stop", btnNormal, func() { p.stackAction("stop") })
	p.updateB = button("Update", btnNormal, p.pull)
	p.remove = button("Remove", btnDanger, p.removeStack)

	p.Flex = tview.NewFlex().SetDirection(tview.FlexRow)
	head := row(p.title, p.start, p.restart, p.stop, p.updateB, p.remove)
	p.status = newMessage(p.Flex, 4)

	p.tabs = newTable(false, true)
	p.tabs.SetSelectedFunc(func(_, c int) { p.tabClicked(c) })
	p.editorBox = tview.NewFlex()
	p.left = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(p.tabs, 1, 0, false).
		AddItem(p.editorBox, 0, 1, false)

	p.units = &unitsTable{Table: newTable(true, false).SetFixed(1, 0)}
	p.units.SetSelectedFunc(func(r, _ int) { p.unitMenu(r) })
	card(p.units, "")
	p.wiring = card(text("").SetScrollable(true), "Mounts, networks & secrets")
	p.logsTitle = text("")
	p.stackLogsB = button("Stack logs", btnGhost, p.stackLogs)
	p.reconnectB = button("Reconnect", btnGhost, func() { p.showLogs(p.logsTitle.GetText(true), p.logUnits) })
	p.logs = card(tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetMaxLines(3000), "")
	p.logs.SetChangedFunc(func() { t.app.Draw() })
	p.right = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(p.units, 5, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(p.wiring, 0, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(row(p.logsTitle, p.stackLogsB, p.reconnectB), 1, 0, false).
		AddItem(p.logs, 0, 1, false)
	p.cols = tview.NewFlex().AddItem(p.left, 0, 3, false).AddItem(nil, 2, 0, false).AddItem(p.right, 0, 2, false)

	p.AddItem(head, 1, 0, false).AddItem(p.status, 0, 0, false).AddItem(nil, 1, 0, false).AddItem(p.cols, 0, 1, false)

	// Like the web UI, open the pod or first container and show the stack's logs
	for _, f := range st.Files {
		if f.Kind == "pod" || f.Kind == "container" {
			p.file = f.Path
			break
		}
	}
	if p.file == "" && len(st.Files) > 0 {
		p.file = st.Files[0].Path
	}
	p.render()
	p.openFile(p.file)
	p.stackLogs()
	return p
}

// Draw puts the units and logs below the editor in a narrow terminal
func (p *stackPage) Draw(screen tcell.Screen) {
	_, _, w, _ := p.GetRect()
	if w < 120 {
		p.cols.SetDirection(tview.FlexRow)
	} else {
		p.cols.SetDirection(tview.FlexColumn)
	}
	p.Flex.Draw(screen)
}

// unitsTable shows each unit in two rows. The second row (image, autostart) is cut to the width
// the other columns leave, so it never pushes the action icons out of a narrow box.
type unitsTable struct {
	*tview.Table
	details []int // rows with a unit's details
}

func (u *unitsTable) Draw(screen tcell.Screen) {
	_, _, w, _ := u.GetInnerRect()
	detail := map[int]bool{}
	for _, r := range u.details {
		detail[r] = true
	}
	rest := 0
	for c := 1; c < u.GetColumnCount(); c++ {
		cw := 0
		for r := 0; r < u.GetRowCount(); r++ {
			if cell := u.GetCell(r, c); !detail[r] {
				cw = max(cw, tview.TaggedStringWidth(cell.Text))
			}
		}
		rest += cw + 1
	}
	for r := range detail {
		u.GetCell(r, 0).SetMaxWidth(max(w-rest, 12))
	}
	u.Table.Draw(screen)
}

func (p *stackPage) focusables() []tview.Primitive {
	r := []tview.Primitive{p.start, p.restart, p.stop, p.updateB}
	if p.canRemove() {
		r = append(r, p.remove)
	}
	r = append(r, p.tabs)
	if p.editor != nil {
		r = append(r, p.editor.focusables()...)
	}
	return append(r, p.units, p.wiring, p.stackLogsB, p.reconnectB, p.logs)
}

func (p *stackPage) destroy() { p.stopLogs() }

func (p *stackPage) update() {
	if st := p.t.stack(p.id); st != nil {
		p.st = *st
	}
	p.render()
	if p.editor != nil {
		p.editor.file = p.fileOf(p.editor.path)
		p.editor.render()
	}
}

func (p *stackPage) fileOf(path string) *QFile {
	for _, f := range p.st.Files {
		if f.Path == path {
			return f
		}
	}
	return nil
}

func (p *stackPage) runnable() []string {
	var units []string
	for _, f := range p.st.Files {
		if f.Unit != "" && (f.Kind == "container" || f.Kind == "pod" || f.Kind == "kube") {
			units = append(units, f.Unit)
		}
	}
	return units
}

func (p *stackPage) actionBusy() bool {
	units := p.runnable()
	return p.busy != "" || slices.ContainsFunc(p.t.ops, func(op Operation) bool {
		return isActive(op) && (op.Stack == p.st.ID || slices.ContainsFunc(op.Steps, func(s OperationStep) bool { return s.Unit != "" && slices.Contains(units, s.Unit) }))
	})
}

func (p *stackPage) canRemove() bool { return strings.HasPrefix(p.st.ID, "d/") && len(p.st.Files) == 0 }

func (p *stackPage) render() {
	st := p.st
	title := "[::b]" + esc(st.Name) + "[::-]   " + dot(st.State) + " " + muted(st.State)
	if strings.HasPrefix(st.ID, "d/") {
		title += "   " + muted("folder")
	}
	if st.AutoUpdate != "none" {
		title += "   " + muted("auto-update: "+st.AutoUpdate)
	}
	p.title.SetText(title)
	busy, none := p.actionBusy(), len(p.runnable()) == 0
	for _, b := range []*tview.Button{p.start, p.restart, p.stop} {
		b.SetDisabled(busy || none)
	}
	p.updateB.SetDisabled(busy || !slices.ContainsFunc(st.Files, func(f *QFile) bool { return f.Image != "" }))
	p.remove.SetDisabled(!p.canRemove())
	setLabel(p.remove, map[bool]string{true: "Remove", false: ""}[p.canRemove()])
	switch {
	case p.err != "":
		p.status.set(th.tBad, p.err)
	case p.busy != "":
		p.status.set(th.tMuted, "Working: "+p.busy+"…")
	default:
		p.status.set("", "")
	}
	p.renderTabs()
	p.renderUnits()
	p.renderWiring()
}

func (p *stackPage) renderTabs() {
	p.tabs.Clear()
	p.tabPaths = nil
	for _, f := range p.st.Files {
		label := strings.TrimPrefix(f.Path, p.st.Dir+"/")
		if p.st.Dir == "" {
			label = f.Path
		}
		if f.Unit != "" {
			label = dot(unitBadge(p.st.Units[f.Unit].Active)) + " " + esc(label)
		} else {
			label = esc(label)
		}
		cell := tview.NewTableCell(" " + label + " ").SetTextColor(th.muted)
		if f.Path == p.file {
			// The open file, like the web UI's highlighted tab
			cell.SetTextColor(th.text).SetAttributes(tcell.AttrBold).SetBackgroundColor(th.chipBg)
			if !th.rich {
				cell.SetTextColor(th.accent).SetAttributes(tcell.AttrBold | tcell.AttrUnderline).SetBackgroundColor(tcell.ColorDefault)
			}
		}
		c := len(p.tabPaths)
		cell.SetClickedFunc(func() bool { p.tabClicked(c); return true })
		p.tabs.SetCell(0, c, cell)
		p.tabPaths = append(p.tabPaths, f.Path)
	}
	c := len(p.tabPaths)
	p.tabs.SetCell(0, c, tview.NewTableCell("  + File ").SetTextColor(th.accent).SetClickedFunc(func() bool { p.tabClicked(c); return true }))
}

func (p *stackPage) tabClicked(c int) {
	if c >= len(p.tabPaths) {
		p.t.newFile(&p.st, func(path string) {
			p.t.async(func() error { p.t.refresh(); return nil }, func(error) { p.selectFile(path) })
		})
		return
	}
	p.selectFile(p.tabPaths[c])
}

// selectFile switches the editor; unlike the browser, it asks before dropping unsaved changes
func (p *stackPage) selectFile(path string) {
	if p.editor != nil && p.editor.dirty() && path != p.file {
		p.t.confirm("Discard the unsaved changes to "+p.file+"?", func() { p.openFile(path) })
		return
	}
	p.openFile(path)
}

func (p *stackPage) openFile(path string) {
	p.file = path
	p.editorBox.Clear()
	p.editor, p.t.editor = nil, nil
	p.renderTabs()
	if path == "" {
		p.editorBox.AddItem(text(th.tMuted+"This stack has no files yet. Add a container or pod with [-]+ File"+th.tMuted+".[-]"), 0, 1, false)
		return
	}
	e := newFileEditor(p.t, path, p.fileOf(path))
	e.onChanged = func() { go p.t.refresh() }
	e.onMoved = func(to string) {
		p.t.async(func() error { p.t.refresh(); return nil }, func(error) { p.openFile(to) })
	}
	e.onDeleted = func() {
		p.t.async(func() error { p.t.refresh(); return nil }, func(error) {
			next := ""
			if len(p.st.Files) > 0 {
				next = p.st.Files[0].Path
			}
			p.openFile(next)
		})
	}
	p.editor, p.t.editor = e, e
	p.editorBox.AddItem(e, 0, 1, false)
}

func (p *stackPage) run(label string, work func() error, then func()) {
	if p.busy != "" {
		return
	}
	p.busy, p.err = label, ""
	p.render()
	p.t.kick()
	p.t.async(work, func(err error) {
		p.busy = ""
		if err != nil {
			p.err = err.Error()
		}
		p.render()
		go p.t.refresh()
		if err == nil && then != nil {
			then()
		}
	})
}

// confirmShared warns that containers sharing the network of the units acted on are stopped first
func (p *stackPage) confirmShared(acted []string, action string, then func()) {
	var parents, others []string
	for _, f := range p.st.Files {
		if f.Unit != "" && slices.Contains(acted, f.Unit) && len(f.SharedBy) > 0 {
			parents = append(parents, f.Unit)
			for _, u := range f.SharedBy {
				if !slices.Contains(acted, u) && !slices.Contains(others, u) {
					others = append(others, u)
				}
			}
		}
	}
	if action == "start" || len(others) == 0 {
		then()
		return
	}
	after := ""
	if action == "restart" {
		after = " and started again afterwards"
	}
	p.t.confirm(fmt.Sprintf("Sharing the network of %s: %s.\n\nThose that are running are stopped first%s. Continue?", strings.Join(parents, ", "), strings.Join(others, ", "), after), then)
}

func (p *stackPage) stackAction(action string) {
	p.confirmShared(p.runnable(), action, func() {
		p.run(action, func() error {
			_, err := p.t.api.tracked(http.MethodPost, "/api/stack-action", map[string]string{"stack": p.st.ID, "action": action})
			return err
		}, nil)
	})
}

func (p *stackPage) unitAction(unit, action string) {
	p.confirmShared([]string{unit}, action, func() {
		p.run(action+" "+unit, func() error {
			_, err := p.t.api.tracked(http.MethodPost, "/api/unit-action", map[string]string{"unit": unit, "action": action})
			return err
		}, nil)
	})
}

func (p *stackPage) pull() {
	p.run("Pulling images (see Activity)", func() error {
		_, err := p.t.api.tracked(http.MethodPost, "/api/pull", map[string]string{"stack": p.st.ID})
		return err
	}, func() {
		p.t.confirm("Images pulled for "+p.st.Name+". Restart the stack to use them?", func() {
			p.stackAction("restart")
			p.stackLogs()
		})
	})
}

func (p *stackPage) removeStack() {
	p.t.confirm(`Remove the empty stack folder "`+p.st.Name+`"?`, func() {
		p.run("remove", func() error {
			return p.t.api.call(http.MethodDelete, "/api/stacks/"+p.st.ID, nil, nil)
		}, func() { p.t.go_("/") })
	})
}

func (p *stackPage) containerName(unit string) string {
	for _, c := range p.st.Containers {
		if c.Unit() == unit && len(c.Names) > 0 {
			return c.Names[0]
		}
	}
	return ""
}

func (p *stackPage) renderUnits() {
	tb := p.units
	tb.Clear()
	tb.details = tb.details[:0]
	p.unitRows = []string{""}
	for c, h := range []string{"Unit", "State", "Container", ""} {
		tb.SetCell(0, c, tview.NewTableCell(th.tMuted+h+"[-]").SetSelectable(false))
	}
	busy := p.actionBusy()
	for _, f := range p.st.Files {
		if f.Unit == "" {
			continue
		}
		unit, f := f.Unit, f
		st := p.st.Units[unit]
		state := st.Sub
		if st.Load == "not-found" {
			state = "not generated"
		} else if state == "" {
			state = "unknown"
		}
		cname := p.containerName(unit)
		r := tb.GetRowCount()
		tb.SetCell(r, 0, tview.NewTableCell(esc(unit)).SetExpansion(1))
		tb.SetCell(r, 1, tview.NewTableCell(dot(unitBadge(st.Active))+" "+esc(state)+" "))
		tb.SetCell(r, 2, tview.NewTableCell(esc(cname)))
		var icons []string
		icon := func(label, action string, enabled bool, do func()) {
			if !enabled {
				return
			}
			icons = append(icons, label)
			tb.SetCell(r, 2+len(icons), tview.NewTableCell(label).SetTextColor(th.accent).SetClickedFunc(func() bool { do(); return true }))
		}
		if st.Active == "active" {
			// The web UI's icons, in characters that terminal fonts have; Enter on the row names them
			icon("↻", "restart", !busy, func() { p.unitAction(unit, "restart") })
			icon("■", "stop", !busy, func() { p.unitAction(unit, "stop") })
		} else {
			icon("►", "start", !busy, func() { p.unitAction(unit, "start") })
		}
		icon("≡", "logs", true, func() { p.showLogs("Logs: "+unit, []string{unit}) })
		icon(">_", "shell", p.t.me.Terminal && cname != "" && st.Active == "active" && f.Kind == "container", func() { p.t.shell(cname) })
		p.unitRows = append(p.unitRows, unit)
		detail := f.Image
		if f.Autostart {
			detail = strings.TrimPrefix(detail+" · starts at boot", " · ")
		}
		tb.SetCell(r+1, 0, tview.NewTableCell(th.tMuted+esc(detail)+"[-]"))
		tb.details = append(tb.details, r+1)
		p.unitRows = append(p.unitRows, unit)
	}
	if tb.GetRowCount() == 1 {
		tb.SetCell(1, 0, tview.NewTableCell(th.tMuted+"No units[-]").SetSelectable(false))
	}
	p.right.ResizeItem(p.units, min(tb.GetRowCount(), 14)+2, 0)
}

// unitMenu offers a unit's actions for keyboard users; the mouse clicks the icons
func (p *stackPage) unitMenu(r int) {
	if r <= 0 || r >= len(p.unitRows) {
		return
	}
	unit := p.unitRows[r]
	st := p.st.Units[unit]
	f := p.fileOfUnit(unit)
	var labels []string
	var acts []func()
	add := func(label string, do func()) { labels, acts = append(labels, label), append(acts, do) }
	if !p.actionBusy() {
		if st.Active == "active" {
			add("Restart", func() { p.unitAction(unit, "restart") })
			add("Stop", func() { p.unitAction(unit, "stop") })
		} else {
			add("Start", func() { p.unitAction(unit, "start") })
		}
	}
	add("Logs", func() { p.showLogs("Logs: "+unit, []string{unit}) })
	if cname := p.containerName(unit); p.t.me.Terminal && cname != "" && st.Active == "active" && f != nil && f.Kind == "container" {
		add("Shell", func() { p.t.shell(cname) })
	}
	if f != nil {
		add("Edit file", func() { p.selectFile(f.Path) })
	}
	add("Cancel", func() {})
	p.t.choose(unit, labels, func(i int) { acts[i]() })
}

func (p *stackPage) fileOfUnit(unit string) *QFile {
	for _, f := range p.st.Files {
		if f.Unit == unit {
			return f
		}
	}
	return nil
}

func (p *stackPage) renderWiring() {
	var b strings.Builder
	isResource := func(n string) bool {
		return slices.ContainsFunc(p.t.resources, func(r resourceInfo) bool { return path.Base(r.File.Path) == n || r.File.Name == n })
	}
	tag := func(s string) string { return fmt.Sprintf(th.tMuted+"%-6s[-] ", s) }
	for _, f := range p.st.Files {
		if len(f.Networks) == 0 && f.NetnsOf == "" && len(f.SharedBy) == 0 && len(f.Mounts) == 0 && len(f.Secrets) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("[::b]" + esc(path.Base(f.Path)) + "[::-]\n")
		for _, n := range f.Networks {
			name := esc(n)
			if isResource(n) {
				name = th.tAccent + name + "[-]"
			}
			b.WriteString(tag("net") + name + "\n")
		}
		if f.NetnsOf != "" {
			b.WriteString(tag("net") + th.tMuted + "shares the network of[-] " + esc(firstNonEmpty(f.NetnsUnit, f.NetnsOf)))
			if f.NetnsUnit == "" {
				b.WriteString(" " + th.tMuted + "no Quadlet here defines it[-]")
			}
			b.WriteString("\n")
		}
		if len(f.SharedBy) > 0 {
			b.WriteString(tag("net") + th.tMuted + "shared with[-] " + esc(strings.Join(f.SharedBy, ", ")) + "\n")
		}
		for _, m := range f.Mounts {
			kind := m.Kind
			switch kind {
			case "bind":
			case "quadlet":
				kind = "vol"
			}
			line := tag(kind) + esc(m.Source) + " " + th.tMuted + "→[-] " + esc(m.Target)
			if m.Options != "" {
				line += " " + th.tMuted + esc(m.Options) + "[-]"
			}
			b.WriteString(line + "\n")
		}
		for _, sec := range f.Secrets {
			target := sec.Target
			if sec.Type == "env" {
				target = "$" + target
			}
			line := tag("secret") + esc(sec.Name) + " " + th.tMuted + "→[-] " + esc(target)
			if slices.ContainsFunc(p.t.secrets, func(s secretInfo) bool { return s.Name == sec.Name && !s.Exists }) {
				line += " " + th.tBad + "missing[-]"
			}
			b.WriteString(line + "\n")
		}
	}
	s := strings.TrimRight(b.String(), "\n")
	p.wiring.SetText(s)
	h := 0
	if s != "" {
		h = min(strings.Count(s, "\n")+1, 10) + 2
	}
	p.right.ResizeItem(p.wiring, h, 0)
}

func (p *stackPage) stackLogs() {
	if units := p.runnable(); len(units) > 0 {
		p.showLogs("Logs", units)
	} else {
		p.stopLogs()
		p.logs.Clear()
		p.logsTitle.SetText("")
	}
}

func (p *stackPage) showLogs(title string, units []string) {
	p.stopLogs()
	p.logUnits = units
	p.logsTitle.SetText("[::b]" + esc(title) + "[::-]")
	p.stackLogsB.SetDisabled(title == "Logs")
	setLabel(p.stackLogsB, map[bool]string{true: "", false: "Stack logs"}[title == "Logs"])
	p.stopLogs = p.t.follow(p.logs, units)
}

/* The file editor: FileEditor.svelte */

type fileEditor struct {
	*tview.Flex
	t        *tui
	path     string
	file     *QFile
	saved    string
	loading  bool
	busy     bool
	working  string
	err      string
	notice   string
	valid    *Validation
	oldValue string // "pending" until saved after moving a value into a secret, then "kept"

	area                                *tview.TextArea
	pathView                            *tview.TextView
	check, history, secrets, move, del  *tview.Button
	saveB, reloadB, deployB, generatedB *tview.Button
	msg                                 *message
	kept                                *buttonRow
	forgetB, keepB                      *tview.Button
	onChanged, onDeleted                func()
	onMoved                             func(string)
}

func newFileEditor(t *tui, path string, file *QFile) *fileEditor {
	e := &fileEditor{t: t, path: path, file: file, loading: true, onChanged: func() {}, onDeleted: func() {}, onMoved: func(string) {}}
	e.pathView = text("")
	e.check = button("Check", btnNormal, e.validate)
	e.history = button("History", btnNormal, e.openHistory)
	e.secrets = button("Secrets", btnNormal, e.openSecrets)
	e.move = button("Move", btnGhost, e.moveFile)
	e.del = button("Delete", btnDanger, e.remove)
	e.area = card(tview.NewTextArea().SetPlaceholder("Loading…").SetWrap(false), "")
	e.area.SetChangedFunc(func() { e.render() })
	e.saveB = button("Save", btnNormal, func() { e.save("", false) })
	e.reloadB = button("Save & reload", btnNormal, func() { e.save("reload", false) })
	e.deployB = button("Deploy", btnPrimary, func() { e.save("restart", false) })
	e.generatedB = button("Show generated unit", btnGhost, func() {
		if e.valid != nil {
			t.textDialog("Generated unit for "+e.path, e.valid.Generated)
		}
	})
	e.forgetB = button("Forget history", btnNormal, e.forgetOldValue)
	e.keepB = button("Keep", btnGhost, func() { e.oldValue = ""; e.render() })

	e.Flex = tview.NewFlex().SetDirection(tview.FlexRow)
	top := []tview.Primitive{e.pathView, e.check, e.history}
	if e.isContainer() {
		top = append(top, e.secrets)
	}
	top = append(top, e.move, e.del)
	bottom := []tview.Primitive{e.saveB, e.reloadB}
	if e.deployable() {
		bottom = append(bottom, e.deployB)
	}
	bottom = append(bottom, nil, e.generatedB)
	e.msg = newMessage(e.Flex, 10)
	e.kept = row(text(th.tWarn+"The value you moved into a secret is still readable in this file's history.[-]"), e.forgetB, e.keepB)
	e.AddItem(row(top...), 1, 0, false).
		AddItem(e.area, 0, 1, false).
		AddItem(row(bottom...), 1, 0, false).
		AddItem(e.msg, 0, 0, false).
		AddItem(e.kept, 0, 0, false)
	e.render()

	t.async(func() error {
		var r struct{ Content string }
		err := t.api.call(http.MethodGet, "/api/file?"+q("path", path), nil, &r)
		e.saved = r.Content
		return err
	}, func(err error) {
		e.loading = false
		if err != nil {
			e.err = err.Error()
		}
		e.area.SetPlaceholder("")
		e.area.SetText(e.saved, false)
		e.render()
	})
	return e
}

func (e *fileEditor) isContainer() bool { return e.file != nil && e.file.Kind == "container" }

func (e *fileEditor) deployable() bool {
	return e.file != nil && e.file.Unit != "" && (e.file.Kind == "container" || e.file.Kind == "pod" || e.file.Kind == "kube")
}

func (e *fileEditor) focusables() []tview.Primitive {
	r := []tview.Primitive{e.check, e.history}
	if e.isContainer() {
		r = append(r, e.secrets)
	}
	r = append(r, e.move, e.del, e.area, e.saveB, e.reloadB)
	if e.deployable() {
		r = append(r, e.deployB)
	}
	r = append(r, e.generatedB)
	if e.oldValue == "kept" {
		r = append(r, e.forgetB, e.keepB)
	}
	return r
}

func (e *fileEditor) dirty() bool { return !e.loading && e.area.GetText() != e.saved }

func (e *fileEditor) applying() bool {
	return slices.ContainsFunc(e.t.ops, func(op Operation) bool { return isActive(op) && op.Label == "Apply "+e.path })
}

func (e *fileEditor) render() {
	mark := ""
	if e.dirty() {
		mark = " " + th.tWarn + "•[-]"
	}
	e.pathView.SetText(muted(esc(e.path)) + mark)
	busy, applying, dirty := e.busy, e.applying(), e.dirty()
	for _, b := range []*tview.Button{e.check, e.history, e.secrets} {
		b.SetDisabled(busy || e.loading)
	}
	e.move.SetDisabled(busy || applying)
	e.del.SetDisabled(busy || applying)
	e.saveB.SetDisabled(busy || applying || !dirty)
	e.reloadB.SetDisabled(busy || applying || !dirty)
	e.deployB.SetDisabled(busy || applying || e.loading)
	e.generatedB.SetDisabled(e.valid == nil || e.valid.Generated == "")
	if e.valid == nil || e.valid.Generated == "" {
		setLabel(e.generatedB, "")
	} else {
		setLabel(e.generatedB, "Show generated unit")
	}

	var b strings.Builder
	if busy {
		b.WriteString(th.tMuted + esc(e.working) + "[-]\n")
	}
	if e.err != "" {
		b.WriteString(th.tBad + esc(e.err) + "[-]\n")
	}
	switch v := e.valid; {
	case v != nil && !v.OK:
		b.WriteString(th.tBad + esc(v.Output) + "[-]\n")
	case v != nil && v.Skipped != "":
		b.WriteString(th.tWarn + esc(v.Skipped) + "[-]\n")
	case e.notice != "" || v != nil:
		b.WriteString(th.tOK + esc(firstNonEmpty(e.notice, "Podman accepts this file.")) + "[-]\n")
		if v != nil && v.Output != "" {
			b.WriteString(th.tWarn + esc(v.Output) + "[-]\n")
		}
	}
	e.msg.setTagged(b.String())
	if e.oldValue == "kept" {
		e.ResizeItem(e.kept, 1, 0)
	} else {
		e.ResizeItem(e.kept, 0, 0)
	}
}

func (e *fileEditor) begin(working string) {
	e.busy, e.working, e.err, e.notice = true, working, "", ""
	e.render()
}

func (e *fileEditor) validate() {
	if e.busy || e.applying() {
		return
	}
	e.begin("Checking with the Quadlet generator…")
	var v Validation
	content := e.area.GetText()
	e.t.async(func() error {
		return e.t.api.call(http.MethodPost, "/api/validate", writeReq{Path: e.path, Content: content}, &v)
	}, func(err error) {
		e.busy = false
		if err != nil {
			e.err = err.Error()
		} else {
			e.valid = &v
		}
		e.render()
	})
}

func (e *fileEditor) save(apply string, force bool) {
	if (e.busy && !force) || e.applying() || e.loading {
		return
	}
	if apply == "restart" && !force && e.file != nil && len(e.file.SharedBy) > 0 {
		e.t.confirm(fmt.Sprintf("Sharing the network of %s: %s.\n\nThose that are running are stopped first and started again afterwards. Continue?", e.file.Unit, strings.Join(e.file.SharedBy, ", ")), func() { e.doSave(apply, false) })
		return
	}
	e.doSave(apply, force)
}

func (e *fileEditor) doSave(apply string, force bool) {
	working := "Saving"
	if apply != "" {
		working += " and queuing " + apply
	}
	e.begin(working + "…")
	content := e.area.GetText()
	var r struct {
		Validation Validation
		ApplyError string
		Operation  *Operation
	}
	e.t.async(func() error {
		return e.t.api.call(http.MethodPut, "/api/file", writeReq{Path: e.path, Content: content, Apply: apply, Force: force}, &r)
	}, func(err error) {
		e.busy = false
		if v, ok := validationOf(err); ok {
			e.valid = &v
			e.render()
			e.t.confirm("Podman rejected this file:\n\n"+v.Output+"\n\nSave anyway?", func() { e.doSave(apply, true) })
			return
		}
		if err != nil {
			e.err = err.Error()
			e.render()
			return
		}
		e.saved, e.valid = content, &r.Validation
		if e.oldValue == "pending" {
			e.oldValue = "kept"
		}
		switch {
		case r.ApplyError != "":
			e.err = r.ApplyError
		case r.Operation != nil:
			e.notice = "Saved. Applying is queued; see Activity for progress and the result."
		default:
			e.notice = "Saved. Reload systemd to apply."
		}
		e.render()
		e.t.kick()
		e.onChanged()
	})
}

func (e *fileEditor) remove() {
	if e.busy || e.applying() {
		return
	}
	e.t.confirm("Delete "+e.path+"? A copy stays in the history.", func() {
		if e.file == nil || e.file.Unit == "" {
			e.doRemove(false)
			return
		}
		e.t.choose("Also stop "+e.file.Unit+" first?", []string{"Stop it first", "Leave it running", "Cancel"}, func(i int) {
			if i < 2 {
				e.doRemove(i == 0)
			}
		})
	})
}

func (e *fileEditor) doRemove(stop bool) {
	e.begin("Deleting (see Activity)…")
	var op Operation
	e.t.kick()
	e.t.async(func() error {
		var err error
		op, err = e.t.api.tracked(http.MethodDelete, "/api/file?"+q("path", e.path, "stop", map[bool]string{true: "1", false: "0"}[stop]), nil)
		return err
	}, func(err error) {
		e.busy = false
		deleted := slices.ContainsFunc(op.Steps, func(s OperationStep) bool { return s.Name == "Delete "+e.path && s.State == "succeeded" })
		if err != nil {
			e.err = err.Error()
			e.render()
		}
		if err == nil || deleted {
			e.onDeleted()
		}
	})
}

func (e *fileEditor) moveFile() {
	if e.busy || e.applying() {
		return
	}
	e.t.prompt("Move or rename to (relative to the Quadlet directory):", e.path, func(to string) {
		to = strings.TrimSpace(to)
		if to == "" || to == e.path {
			return
		}
		e.begin("Moving…")
		var r struct{ ApplyError string }
		e.t.async(func() error {
			return e.t.api.call(http.MethodPost, "/api/file/move", map[string]string{"from": e.path, "to": to}, &r)
		}, func(err error) {
			e.busy = false
			if err != nil {
				e.err = err.Error()
				e.render()
				return
			}
			if r.ApplyError != "" {
				e.t.warning = r.ApplyError
			}
			e.t.kick()
			e.onMoved(to)
		})
	})
}

func (e *fileEditor) forgetOldValue() {
	e.t.confirm("Forget all saved versions of "+e.path+"? They cannot be restored afterwards.", func() {
		e.t.async(func() error {
			return e.t.api.call(http.MethodDelete, "/api/history?"+q("path", e.path), nil, nil)
		}, func(err error) {
			if err != nil {
				e.err = err.Error()
			} else {
				e.oldValue = ""
			}
			e.render()
		})
	})
}

func (e *fileEditor) openHistory() {
	e.t.openHistory(e.path, e.area.GetText(), func(v Version, content string) {
		e.area.SetText(content, false)
		e.notice = "Loaded the version from " + v.Time.Local().Format("2006-01-02 15:04:05") + ". Save to keep it."
		e.render()
	})
}

func (e *fileEditor) openSecrets() {
	e.t.openSecretHelper(e.path, e.area.GetText(), func(next, notice string, moved bool) {
		e.area.SetText(next, false)
		e.notice = notice
		if moved {
			e.oldValue = "pending"
		}
		e.render()
	})
}

// kick reads Activity soon, so a new action shows at once
func (t *tui) kick() { go t.loadOps() }

/* History: HistoryDialog.svelte */

func (t *tui) openHistory(path, current string, restore func(Version, string)) {
	var d *dialog
	var versions []Version
	var selected *Version
	content := ""
	list := tview.NewTable().SetSelectable(true, false)
	list.SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	diff := tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetWrap(false)
	diff.SetBorder(true).SetTitle(" " + th.tBad + "- saved version[-]  " + th.tOK + "+ current editor[-] ").SetTitleAlign(tview.AlignLeft)
	errView := text("")
	forget := button("Forget history", btnDanger, nil)
	closeB := button("Close", btnNormal, func() { d.close() })
	load := button("Load this version", btnPrimary, func() {
		if selected != nil {
			d.close()
			restore(*selected, content)
		}
	})
	load.SetDisabled(true)
	pick := func(v Version) {
		t.async(func() error {
			var r struct{ Content string }
			err := t.api.call(http.MethodGet, "/api/history/version?"+q("path", path, "id", v.ID), nil, &r)
			content = r.Content
			return err
		}, func(err error) {
			if err != nil {
				errView.SetText(th.tBad + esc(err.Error()) + "[-]")
				return
			}
			selected = &v
			load.SetDisabled(false)
			diff.SetText(renderDiff(content, current)).ScrollToBeginning()
		})
	}
	list.SetSelectionChangedFunc(func(r, _ int) {
		if r < len(versions) {
			pick(versions[r])
		}
	})
	render := func() {
		list.Clear()
		for i, v := range versions {
			list.SetCell(i, 0, tview.NewTableCell(v.Time.Local().Format("2006-01-02 15:04:05")))
		}
		if len(versions) == 0 {
			diff.SetText(th.tMuted + "No earlier versions yet. Every save keeps the previous version here (the last 50).[-]")
			load.SetDisabled(true)
		}
	}
	forget.SetSelectedFunc(func() {
		t.confirm(fmt.Sprintf("Forget all %d saved version(s) of %s? They cannot be restored afterwards.", len(versions), path), func() {
			t.async(func() error {
				return t.api.call(http.MethodDelete, "/api/history?"+q("path", path), nil, nil)
			}, func(err error) {
				if err != nil {
					errView.SetText(th.tBad + esc(err.Error()) + "[-]")
					return
				}
				versions, selected = nil, nil
				render()
			})
		})
	})
	body := tview.NewFlex().AddItem(list, 22, 0, true).AddItem(nil, 1, 0, false).AddItem(diff, 0, 1, false)
	box := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(body, 0, 1, true).
		AddItem(errView, 1, 0, false).
		AddItem(row(forget, nil, closeB, load), 1, 0, false)
	boxed(box, "History of "+path)
	d = t.openDialog("history", box, 0, 0, []tview.Primitive{list, diff, forget, closeB, load}, nil)
	t.async(func() error {
		return t.api.call(http.MethodGet, "/api/history?"+q("path", path), nil, &versions)
	}, func(err error) {
		if err != nil {
			errView.SetText(th.tBad + esc(err.Error()) + "[-]")
		}
		render()
		if len(versions) > 0 {
			list.Select(0, 0)
			pick(versions[0])
		}
	})
}

// renderDiff shows a line diff of a against b, with long unchanged runs collapsed
func renderDiff(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	if len(x)*len(y) > 4_000_000 {
		return th.tMuted + "These versions are too long to compare here.[-]"
	}
	// longest common subsequence, from the end
	lcs := make([][]int, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type line struct {
		op   byte
		text string
	}
	var out []line
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out = append(out, line{' ', x[i]})
			i, j = i+1, j+1
		case j < len(y) && (i == len(x) || lcs[i][j+1] >= lcs[i+1][j]):
			out = append(out, line{'+', y[j]})
			j++
		default:
			out = append(out, line{'-', x[i]})
			i++
		}
	}
	if !slices.ContainsFunc(out, func(l line) bool { return l.op != ' ' }) {
		return th.tMuted + "The same as the editor.[-]"
	}
	var s strings.Builder
	const margin = 3
	near := func(k int) bool {
		for d := max(0, k-margin); d <= min(len(out)-1, k+margin); d++ {
			if out[d].op != ' ' {
				return true
			}
		}
		return false
	}
	skipped := 0
	for k, l := range out {
		if l.op == ' ' && !near(k) {
			skipped++
			continue
		}
		if skipped > 0 {
			fmt.Fprintf(&s, th.tMuted+"⋯ %d unchanged lines[-]\n", skipped)
			skipped = 0
		}
		switch l.op {
		case '+':
			s.WriteString(th.tOK + "+ " + esc(l.text) + "[-]\n")
		case '-':
			s.WriteString(th.tBad + "- " + esc(l.text) + "[-]\n")
		default:
			s.WriteString("  " + esc(l.text) + "\n")
		}
	}
	if skipped > 0 {
		fmt.Fprintf(&s, th.tMuted+"⋯ %d unchanged lines[-]\n", skipped)
	}
	return s.String()
}

/* Secrets for a container: SecretHelperDialog.svelte */

func (t *tui) openSecretHelper(filePath, content string, apply func(next, notice string, moved bool)) {
	var d *dialog
	envs, binds := secretCandidates(filePath, content)
	errView := text("")
	busy := false
	var ring []tview.Primitive
	box := tview.NewFlex().SetDirection(tview.FlexRow)
	box.AddItem(text(th.tMuted+"Values move into Podman's secret store and are never shown again. Secrets are created immediately; the file change lands in the editor for you to review and save.[-]"), 3, 0, false)

	exists := func(n string) bool {
		var ss []secretInfo
		t.api.call(http.MethodGet, "/api/secrets", nil, &ss)
		t.ui(func() { t.secrets = ss })
		return slices.ContainsFunc(ss, func(s secretInfo) bool { return s.Name == n && s.Exists })
	}
	// move creates the secret, asking first if it exists, then hands the rewritten file back
	move := func(name string, body map[string]any, line int, typ, target, notice string, moved bool) {
		next, err := withSecretRef(content, line, name, typ, target)
		if err != nil {
			errView.SetText(th.tBad + esc(err.Error()) + "[-]")
			return
		}
		if busy {
			return
		}
		busy = true
		errView.SetText("")
		var found bool
		t.async(func() error { found = exists(name); return nil }, func(error) {
			create := func() {
				body["name"], body["replace"] = name, true
				t.async(func() error {
					_, err := t.api.tracked(http.MethodPost, "/api/secrets", body)
					return err
				}, func(err error) {
					busy = false
					if err != nil {
						errView.SetText(th.tBad + esc(err.Error()) + "[-]")
						return
					}
					d.close()
					apply(next, notice, moved)
				})
			}
			if !found {
				create()
				return
			}
			busy = false
			t.choose(`Replace the value of the existing secret "`+name+`"?`, []string{"Replace", "Cancel"}, func(c int) {
				if c == 0 {
					busy = true
					create()
				}
			})
		})
	}
	input := func(placeholder string) *tview.InputField {
		in := tview.NewInputField().SetPlaceholder(placeholder).SetFieldWidth(0)
		in.SetFieldStyle(tcell.StyleDefault.Underline(true))
		in.SetPlaceholderStyle(tcell.StyleDefault.Foreground(th.muted).Underline(true))
		return in
	}

	box.AddItem(text("[::b]Environment variables[::-]"), 1, 0, false)
	for _, e := range envs {
		in := input(e.Suggested)
		b := button("Move to secret", btnNormal, func() {
			name := firstNonEmpty(strings.TrimSpace(in.GetText()), e.Suggested)
			move(name, map[string]any{"value": e.Value}, e.Line, "env", e.Key,
				`Created secret "`+name+`" and replaced Environment=`+e.Key+`. Save to apply.`, true)
		})
		box.AddItem(tview.NewFlex().AddItem(text(esc(e.Key+"="+e.Masked)), 0, 1, false).AddItem(in, 30, 0, false).AddItem(nil, 1, 0, false).AddItem(b, width(b), 0, false), 1, 0, false)
		ring = append(ring, in, b)
	}
	if len(envs) == 0 {
		box.AddItem(text(th.tMuted+"No single-value Environment= lines.[-]"), 1, 0, false)
	}
	box.AddItem(nil, 1, 0, false).AddItem(text("[::b]Mounted files[::-]"), 1, 0, false)
	for _, m := range binds {
		in := input(m.Suggested)
		b := button("Move to secret", btnNormal, func() {
			name := firstNonEmpty(strings.TrimSpace(in.GetText()), m.Suggested)
			move(name, map[string]any{"fromFile": m.Source}, m.Line, "mount", m.Target,
				`Created secret "`+name+`" from `+m.Source+`. It is mounted read-only at `+m.Target+`; add uid=, gid= or mode= if the app needs them. Save to apply.`, false)
		})
		box.AddItem(tview.NewFlex().AddItem(text(esc(m.Source+" → "+m.Target)), 0, 1, false).AddItem(in, 30, 0, false).AddItem(nil, 1, 0, false).AddItem(b, width(b), 0, false), 1, 0, false)
		ring = append(ring, in, b)
	}
	if len(binds) == 0 {
		box.AddItem(text(th.tMuted+"No bind mounts.[-]"), 1, 0, false)
	} else {
		box.AddItem(text(th.tMuted+"Only use this for single files such as keys; directories cannot become secrets.[-]"), 1, 0, false)
	}

	box.AddItem(nil, 1, 0, false).AddItem(text("[::b]Use an existing secret[::-]"), 1, 0, false)
	var names []string
	for _, s := range t.secrets {
		if s.Exists {
			names = append(names, s.Name)
		}
	}
	existing := tview.NewDropDown().SetOptions(append([]string{"Choose a secret"}, names...), nil).SetCurrentOption(0)
	refType := tview.NewDropDown().SetOptions([]string{"as environment variable", "as file"}, nil).SetCurrentOption(0)
	target := input("VARIABLE (default: secret name)")
	refType.SetSelectedFunc(func(_ string, i int) {
		target.SetPlaceholder(map[int]string{0: "VARIABLE (default: secret name)", 1: "/run/secrets/<name>"}[i])
	})
	insert := button("Insert", btnNormal, func() {
		i, name := existing.GetCurrentOption()
		if i <= 0 {
			return
		}
		ti, _ := refType.GetCurrentOption()
		next, err := withSecretRef(content, -1, name, []string{"env", "mount"}[ti], strings.TrimSpace(target.GetText()))
		if err != nil {
			errView.SetText(th.tBad + esc(err.Error()) + "[-]")
			return
		}
		d.close()
		apply(next, `Added a reference to "`+name+`". Save to apply.`, false)
	})
	box.AddItem(tview.NewFlex().AddItem(existing, 0, 1, false).AddItem(nil, 1, 0, false).AddItem(refType, 0, 1, false).AddItem(nil, 1, 0, false).AddItem(target, 0, 1, false).AddItem(nil, 1, 0, false).AddItem(insert, width(insert), 0, false), 1, 0, false)
	ring = append(ring, existing, refType, target, insert)
	closeB := button("Close", btnNormal, func() { d.close() })
	ring = append(ring, closeB)
	box.AddItem(errView, 0, 1, false).AddItem(row(nil, closeB), 1, 0, false)
	boxed(box, "Secrets for "+filePath)
	d = t.openDialog("secrets", box, 0, 0, ring, nil)
}

/* New file: NewFileDialog.svelte */

// createFile creates a file from the editor's point of view: saved, then systemd reloaded
func (t *tui) createFile(path, content string) error {
	var r struct{ ApplyError string }
	err := t.api.call(http.MethodPost, "/api/file", writeReq{Path: path, Content: content, Apply: "reload"}, &r)
	if v, ok := validationOf(err); ok {
		return fmt.Errorf("%s", v.Output)
	}
	if r.ApplyError != "" {
		t.ui(func() { t.warning = r.ApplyError })
	}
	t.kick()
	return err
}

func (t *tui) newFile(st *stackView, done func(path string)) {
	var d *dialog
	kind, name, joinPod := "container", "", true
	podRef := ""
	for _, f := range st.Files {
		if f.Kind == "pod" {
			podRef = path.Base(f.Path)
		}
	}
	// Top-level stacks are named after their pod or unit, a good default for the first file
	if len(st.Files) == 0 {
		name = st.Name
	}
	info := text("")
	errView := text("")
	filePath := func() string {
		if name == "" {
			return ""
		}
		dir := ""
		if st.Dir != "" {
			dir = st.Dir + "/"
		}
		return dir + name + "." + kind
	}
	update := func() {
		if p := filePath(); p != "" {
			info.SetText(th.tMuted + "Creates [-]" + esc(p) + th.tMuted + " from a template and reloads systemd.[-]")
		} else {
			info.SetText("")
		}
	}
	form := tview.NewForm()
	form.AddDropDown("Type", prefixed(templateKinds, "."), 0, func(_ string, i int) {
		if i >= 0 {
			kind = templateKinds[i]
			update()
		}
	})
	form.AddInputField("Name", name, 0, nil, func(s string) { name = strings.TrimSpace(s); update() })
	if podRef != "" {
		form.AddCheckbox("Join the pod "+podRef, true, func(c bool) { joinPod = c })
	}
	form.AddButton("Cancel", func() { d.close() })
	form.AddButton("Create", func() {
		if !templateNameRe.MatchString(name) {
			errView.SetText(th.tBad + "Use letters, digits, dot, dash, underscore or @.[-]")
			return
		}
		pod := ""
		if kind == "container" && joinPod {
			pod = podRef
		}
		p := filePath()
		t.async(func() error {
			var r struct{ Content string }
			if err := t.api.call(http.MethodGet, "/api/template?"+q("kind", kind, "name", name, "pod", pod), nil, &r); err != nil {
				return err
			}
			return t.createFile(p, r.Content)
		}, func(err error) {
			if err != nil {
				errView.SetText(th.tBad + esc(err.Error()) + "[-]")
				return
			}
			d.close()
			done(p)
		})
	})
	styleForm(form)
	update()
	box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(form, 0, 1, true).AddItem(info, 2, 0, false).AddItem(errView, 4, 0, false)
	boxed(box, "New file in "+st.Name)
	d = t.openDialog("newfile", box, 70, 18, nil, nil)
}

func prefixed(ss []string, p string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = p + s
	}
	return out
}

// styleForm sets a form's layout; paint gives it the theme's colours
func styleForm(f *tview.Form) {
	f.SetButtonsAlign(tview.AlignRight)
}

/* Import: ImportDialog.svelte */

func (t *tui) openImport() {
	if !t.me.Podlet {
		t.alert("Import needs podlet on the PATH. The installer offers to install it.")
		return
	}
	var d *dialog
	box := tview.NewFlex().SetDirection(tview.FlexRow)
	boxed(box, "Import from docker run or compose")
	errView := text("")
	input := tview.NewTextArea().SetPlaceholder("docker run -d --name web -p 8080:80 nginx")
	input.SetBorder(true)
	var step1 func()
	step2 := func(files []importedFile) {
		box.Clear()
		form := tview.NewForm()
		for i := range files {
			form.AddInputField(fmt.Sprintf("File %d", i+1), files[i].Name, 0, nil, func(s string) { files[i].Name = s })
			lines := min(16, strings.Count(files[i].Content, "\n")+1)
			form.AddTextArea("", files[i].Content, 0, lines, 0, func(s string) { files[i].Content = s })
		}
		var folders []string
		for _, s := range t.stacks {
			if strings.HasPrefix(s.ID, "d/") {
				folders = append(folders, s.Name)
			}
		}
		target := ""
		form.AddInputField("Stack folder", "", 0, nil, func(s string) { target = strings.TrimSpace(s) })
		form.GetFormItemByLabel("Stack folder").(*tview.InputField).
			SetPlaceholder("new or existing folder").
			SetAutocompleteFunc(func(cur string) []string {
				var out []string
				for _, f := range folders {
					if strings.HasPrefix(f, cur) {
						out = append(out, f)
					}
				}
				return out
			})
		form.AddButton("‹ Back", step1)
		form.AddButton("Cancel", func() { d.close() })
		form.AddButton("Create files", func() {
			if target == "" {
				errView.SetText(th.tBad + "Choose or name a stack folder.[-]")
				return
			}
			dir := target
			t.async(func() error {
				if !slices.Contains(folders, dir) {
					if err := t.api.call(http.MethodPost, "/api/stacks", map[string]string{"name": dir}, nil); err != nil {
						return err
					}
				}
				for _, f := range files {
					if err := t.createFile(dir+"/"+f.Name, f.Content); err != nil {
						return err
					}
				}
				t.refresh()
				return nil
			}, func(err error) {
				if err != nil {
					errView.SetText(th.tBad + esc(err.Error()) + "[-]")
					return
				}
				d.close()
				t.go_("/stack/d/" + dir)
			})
		})
		styleForm(form)
		box.AddItem(form, 0, 1, true).AddItem(errView, 3, 0, false)
		d.ring = nil // the form moves its own focus with Tab
		t.app.SetFocus(form)
	}
	step1 = func() {
		box.Clear()
		convert := button("Convert", btnPrimary, nil)
		cancel := button("Cancel", btnNormal, func() { d.close() })
		convert.SetSelectedFunc(func() {
			in := input.GetText()
			if strings.TrimSpace(in) == "" {
				return
			}
			var r struct{ Files []importedFile }
			t.async(func() error {
				return t.api.call(http.MethodPost, "/api/convert", map[string]string{"input": in}, &r)
			}, func(err error) {
				if err != nil {
					errView.SetText(th.tBad + esc(err.Error()) + "[-]")
					return
				}
				errView.SetText("")
				step2(r.Files)
			})
		})
		box.AddItem(text("Paste a [::b]docker run …[::-] / [::b]podman run …[::-] command or a compose file"), 1, 0, false).
			AddItem(input, 0, 1, true).
			AddItem(errView, 3, 0, false).
			AddItem(row(nil, cancel, convert), 1, 0, false)
		if d != nil {
			d.ring = []tview.Primitive{input, cancel, convert}
		}
		t.app.SetFocus(input)
	}
	d = t.openDialog("import", box, 0, 0, nil, nil)
	step1()
}
