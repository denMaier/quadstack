package main

// `quadstack` shows the web UI's pages in a terminal. It runs as the account that owns the
// Quadlets, opened over SSH or on the console, which have already signed that account in, so
// it opens no port and has no sign-in of its own. It calls the web UI's API handlers in-process
// (localAPI), so checks, actions and their results are the same as in the browser.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

/* In-process API */

// localAPI calls the web UI's /api handlers without HTTP. MCP grant changes and the
// websockets are left out: the web service serves MCP and keeps its grants in memory, and the
// TUI follows logs and opens shells directly.
type localAPI struct{ mux *http.ServeMux }

func newLocalAPI(s *Server) *localAPI {
	mux := http.NewServeMux()
	for pattern, h := range s.apiRoutes() {
		method, p, _ := strings.Cut(pattern, " ")
		if strings.HasPrefix(p, "/api/") && (!strings.HasPrefix(p, "/api/mcp") || method == "GET") {
			mux.Handle(pattern, h)
		}
	}
	return &localAPI{mux: mux}
}

// recorder keeps a handler's response
type recorder struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(code int)        { r.code = code }

type apiError struct {
	status int
	msg    string
	body   []byte
}

func (e *apiError) Error() string { return e.msg }

func (a *localAPI) call(method, target string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	r, err := http.NewRequest(method, target, reader)
	if err != nil {
		return err
	}
	w := &recorder{header: http.Header{}, code: http.StatusOK}
	a.mux.ServeHTTP(w, r)
	data := w.body.Bytes()
	if w.code >= 400 {
		var e struct{ Error string }
		json.Unmarshal(data, &e)
		return &apiError{w.code, firstNonEmpty(e.Error, http.StatusText(w.code)), data}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// tracked starts an action and waits for its outcome, like api.ts does
func (a *localAPI) tracked(method, target string, body any) (Operation, error) {
	var r struct{ Operation Operation }
	if err := a.call(method, target, body, &r); err != nil {
		return Operation{}, err
	}
	op := r.Operation
	for op.State == "queued" || op.State == "running" {
		time.Sleep(500 * time.Millisecond)
		if err := a.call(http.MethodGet, "/api/operations/"+op.ID, nil, &op); err != nil {
			return op, fmt.Errorf("could not confirm the action's outcome. It may still be running; check Activity before retrying. %w", err)
		}
	}
	if op.State != "succeeded" {
		return op, &apiError{http.StatusBadGateway, firstNonEmpty(op.Error, "Action "+op.State), nil}
	}
	return op, nil
}

func q(kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v.Encode()
}

// validationOf returns the validation of a save that Podman rejected (422)
func validationOf(err error) (Validation, bool) {
	var e *apiError
	var body struct{ Validation *Validation }
	if errors.As(err, &e) && e.status == http.StatusUnprocessableEntity && json.Unmarshal(e.body, &body) == nil && body.Validation != nil {
		return *body.Validation, true
	}
	return Validation{}, false
}

// What the API returns, as the TUI reads it
type (
	meInfo struct {
		Version, Name, Host, QuadletDir, Journal string
		Validation, Podlet, Terminal             bool
	}
	resourceInfo struct {
		File   QFile     `json:"file"`
		Stack  string    `json:"stack"`
		UsedBy []string  `json:"usedBy"`
		State  UnitState `json:"state"`
	}
	secretInfo struct {
		Name, Driver, Created, Updated string
		Exists                         bool
		UsedBy                         []secretUse
	}
)

/* Look */

func opBadge(state string) string {
	switch state {
	case "succeeded":
		return "running"
	case "failed", "timed_out", "cancelled", "unknown":
		return "failed"
	case "running", "queued":
		return "busy"
	}
	return "stopped"
}

func isActive(op Operation) bool { return op.State == "queued" || op.State == "running" }

func esc(s string) string { return tview.Escape(s) }

/* Widgets */

// row lays out items side by side: buttons at the width of their current label, a nil item as
// flexible space
func row(items ...tview.Primitive) *buttonRow {
	f := &buttonRow{tview.NewFlex()}
	for i, p := range items {
		if i > 0 {
			f.AddItem(nil, 1, 0, false)
		}
		switch v := p.(type) {
		case nil:
			f.AddItem(nil, 0, 1, false)
		case *tview.Button:
			f.AddItem(v, width(v), 0, false)
		default:
			f.AddItem(v, 0, 1, false)
		}
	}
	return f
}

type buttonRow struct{ *tview.Flex }

func (f *buttonRow) Draw(screen tcell.Screen) {
	for i := 0; i < f.GetItemCount(); i++ {
		if b, ok := f.GetItem(i).(*tview.Button); ok {
			f.ResizeItem(b, width(b), 0)
		}
	}
	f.Flex.Draw(screen)
}

func text(s string) *tview.TextView {
	return tview.NewTextView().SetDynamicColors(true).SetWrap(true).SetWordWrap(true).SetText(s)
}

// lines is the height of a text in a box of the given width
func lines(s string, w int) int {
	n := 0
	for _, l := range strings.Split(s, "\n") {
		n += max(1, (tview.TaggedStringWidth(l)+w-1)/max(w, 1))
	}
	return n
}

// message is a box for errors, warnings and notices; it takes no room while empty
type message struct {
	*tview.TextView
	parent *tview.Flex
	max    int
}

func newMessage(parent *tview.Flex, maxLines int) *message {
	m := &message{TextView: text(""), parent: parent, max: maxLines}
	m.SetScrollable(true)
	return m
}

// set shows s in the colour of a style tag such as th.tBad; an empty tag keeps the text colour
func (m *message) set(tag, s string) {
	s = strings.TrimSpace(s)
	if s != "" {
		s = tag + esc(s)
		if tag != "" {
			s += "[-]"
		}
	}
	m.SetText(s)
	m.fit()
}

func (m *message) setTagged(s string) {
	m.SetText(strings.TrimSpace(s))
	m.fit()
}

func (m *message) fit() {
	s := m.GetText(false)
	h := 0
	if strings.TrimSpace(s) != "" {
		_, _, w, _ := m.parent.GetInnerRect()
		h = min(lines(s, max(w, 40)), m.max)
	}
	m.parent.ResizeItem(m, h, 0)
}

/* The application */

type page interface {
	tview.Primitive
	focusables() []tview.Primitive
	update()  // stacks or activity changed
	destroy() // the page is left
}

type dialog struct {
	name   string
	ring   []tview.Primitive        // tab order; nil lets the dialog handle Tab itself
	ringFn func() []tview.Primitive // a tab order that changes with the dialog's state
	close  func()
}

type tui struct {
	srv *Server
	api *localAPI
	app *tview.Application

	me        meInfo
	user      string
	stacks    []stackView
	resources []resourceInfo
	warnings  []string
	loadErr   string
	secrets   []secretInfo
	ops       []Operation
	opsErr    string
	warning   string // e.g. a file moved but its reload was not queued

	route   string
	current page
	editor  *fileEditor // receives Ctrl+S

	root, body       *tview.Flex
	sidebar          *hideable
	mainCol, content *tview.Flex
	pages            *tview.Pages
	nav              []*tview.Button
	navRoutes        []string
	search           *tview.InputField
	stackTable       *tview.Table
	shown            []stackView
	banner           *message
	activity         *activityPanel
	hint             *tview.TextView
	host, who        *tview.TextView
	dialogs          []*dialog
	sideButtons      []tview.Primitive

	refreshing sync.Mutex
}

func runTUI() error {
	// After `sudo -iu <account>` the account's runtime directory is often not set, but systemd's
	// user bus and Podman's socket are found through it
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		if dir := fmt.Sprintf("/run/user/%d", os.Getuid()); isDir(dir) {
			os.Setenv("XDG_RUNTIME_DIR", dir)
		}
	}
	cfg, err := LoadLocalConfig()
	if err != nil {
		return err
	}
	s := &Server{
		cfg:     cfg,
		auth:    &Authenticator{cfg: cfg},
		files:   &Files{cfg: cfg},
		systemd: &Systemd{},
		podman:  newPodman(cfg.PodmanSocket),
		grants:  newGrants(cfg),
		audit:   newAudit(cfg),
	}
	t := &tui{srv: s, api: newLocalAPI(s), app: tview.NewApplication(), route: "/"}
	if u, err := user.Current(); err == nil {
		t.user = u.Username
	}
	// The screen comes first: the colours depend on what the terminal can show
	screen, err := tcell.NewScreen()
	if err != nil {
		return err
	}
	t.app.SetScreen(screen)
	setTheme(screen.Colors())
	t.build()
	t.app.SetRoot(t.pages, true).EnableMouse(true).EnablePaste(true)
	t.go_("/")
	go func() {
		var me meInfo
		t.api.call(http.MethodGet, "/api/me", nil, &me)
		t.ui(func() {
			t.me = me
			t.host.SetText(th.tMuted + esc(me.Host) + "[-]")
			t.renderBanner()
		})
		t.loadSecrets()
		t.loadOps()
		t.loadStacks()
		t.poll()
	}()
	return t.app.Run()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func (t *tui) build() {
	// Header: the brand and host, the page links and the account, as in the web UI
	brand := button("Quadstack", btnBrand, func() { t.navigate("/") })
	t.host = text("")
	t.navRoutes = []string{"/resources", "/secrets", "/images", "/mcp"}
	header := bar()
	header.SetDirection(tview.FlexColumn)
	header.AddItem(nil, 1, 0, false).AddItem(brand, width(brand), 0, false).AddItem(nil, 2, 0, false).AddItem(t.host, 0, 1, false)
	t.nav = nil
	for i, label := range []string{"Networks & Volumes", "Secrets", "Images", "AI access"} {
		route := t.navRoutes[i]
		b := button(label, btnNav, func() { t.navigate(route) })
		t.nav = append(t.nav, b)
		header.AddItem(b, width(b), 0, false).AddItem(nil, 1, 0, false)
	}
	t.who = text(muted(esc(t.user))).SetTextAlign(tview.AlignRight)
	header.AddItem(t.who, 0, 1, false).AddItem(nil, 1, 0, false)

	// Sidebar: new stack, import, search and the stack list
	newStack := button("+ New stack", btnPrimary, t.newStack)
	importBtn := button("Import", btnNormal, t.openImport)
	t.search = tview.NewInputField().SetPlaceholder("Search stacks").SetFieldWidth(0)
	t.search.SetChangedFunc(func(string) { t.renderSidebar() })
	t.stackTable = newTable(true, false)
	t.stackTable.SetSelectedFunc(func(r, _ int) {
		if r < len(t.shown) {
			t.navigate("/stack/" + t.shown[r].ID)
		}
	})
	t.sideButtons = []tview.Primitive{newStack, importBtn}
	side := bar()
	side.SetBorderPadding(1, 0, 1, 1)
	side.AddItem(row(newStack, importBtn), 1, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(t.search, 1, 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(t.stackTable, 0, 1, false)
	t.sidebar = &hideable{tview.NewFlex().AddItem(side, 0, 1, false).AddItem(newRule(true), 1, 0, false)}

	t.mainCol = tview.NewFlex().SetDirection(tview.FlexRow)
	t.banner = newMessage(t.mainCol, 6)
	t.activity = newActivity(t, t.mainCol)
	t.content = tview.NewFlex()
	t.mainCol.AddItem(t.banner, 0, 0, false).AddItem(t.activity, 3, 0, false).AddItem(nil, 1, 0, false).AddItem(t.content, 0, 1, false)
	t.mainCol.SetBorderPadding(1, 0, 2, 2)

	t.body = tview.NewFlex().AddItem(t.sidebar, sidebarWidth, 0, false).AddItem(t.mainCol, 0, 1, false)
	t.hint = text("")
	foot := bar()
	foot.SetDirection(tview.FlexColumn)
	foot.AddItem(nil, 1, 0, false).AddItem(t.hint, 0, 1, false)
	t.root = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(header, 1, 0, false).
		AddItem(newRule(false), 1, 0, false).
		AddItem(t.body, 0, 1, false).
		AddItem(foot, 1, 0, false)
	t.pages = tview.NewPages().AddPage("main", t.root, true, true)

	t.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		// Small terminals: like the web UI on a phone, the stack list only shows on the start page
		w, _ := screen.Size()
		side := sidebarWidth
		if w < 110 && t.route != "/" {
			side = 0
		}
		t.body.ResizeItem(t.sidebar, side, 0)
		t.banner.fit()
		t.activity.fit()
		t.renderHint()
		screen.Fill(' ', tcell.StyleDefault.Background(th.bg).Foreground(th.text))
		paint(t.pages, th.bg)
		return false
	})
	t.app.SetInputCapture(t.keys)
}

const sidebarWidth = 32

// hideable draws nothing at width 0; items of fixed width would otherwise still draw
type hideable struct{ *tview.Flex }

func (h *hideable) Draw(screen tcell.Screen) {
	if _, _, w, _ := h.GetRect(); w > 0 {
		h.Flex.Draw(screen)
	}
}

// renderHint shows the keys that matter where the focus is
func (t *tui) renderHint() {
	keys := "Tab or arrows move · Enter open · Esc back · F1 Stacks · F2–F5 pages · Ctrl+C quit"
	switch {
	case len(t.dialogs) > 0:
		keys = "Tab or arrows move · Enter choose · Esc close"
	case t.editor != nil && t.editor.area.HasFocus():
		keys = "Ctrl+S save & reload · Tab leaves the editor · Esc back"
	}
	t.hint.SetText(muted(keys))
}

func (t *tui) keys(ev *tcell.EventKey) *tcell.EventKey {
	switch ev.Key() {
	case tcell.KeyCtrlC:
		t.leave(t.app.Stop)
		return nil
	case tcell.KeyCtrlS:
		if t.editor != nil && (len(t.dialogs) == 0 || t.dialogs[len(t.dialogs)-1].name == "editor") {
			t.editor.save("reload", false)
		}
		return nil
	case tcell.KeyEscape:
		if len(t.dialogs) > 0 {
			t.dialogs[len(t.dialogs)-1].close()
			return nil
		}
		if t.route != "/" {
			t.navigate("/")
			return nil
		}
	case tcell.KeyLeft, tcell.KeyRight, tcell.KeyUp, tcell.KeyDown:
		// On a button the arrow keys move between controls, as Tab does
		if b, ok := t.app.GetFocus().(*tview.Button); ok && b != nil {
			if ring := t.ring(); ring != nil {
				t.cycle(ring, ev.Key() == tcell.KeyRight || ev.Key() == tcell.KeyDown)
				return nil
			}
		}
	case tcell.KeyTab, tcell.KeyBacktab:
		ring := t.ring()
		if ring == nil {
			return ev
		}
		t.cycle(ring, ev.Key() == tcell.KeyTab)
		return nil
	case tcell.KeyF1, tcell.KeyF2, tcell.KeyF3, tcell.KeyF4, tcell.KeyF5:
		if len(t.dialogs) == 0 {
			t.navigate(append([]string{"/"}, t.navRoutes...)[ev.Key()-tcell.KeyF1])
			return nil
		}
	case tcell.KeyRune:
		if ev.Modifiers()&tcell.ModAlt != 0 && len(t.dialogs) == 0 {
			if i := int(ev.Rune() - '1'); i >= 0 && i <= 4 {
				t.navigate(append([]string{"/"}, t.navRoutes...)[i])
				return nil
			}
		}
	}
	return ev
}

func (t *tui) ring() []tview.Primitive {
	if len(t.dialogs) > 0 {
		d := t.dialogs[len(t.dialogs)-1]
		if d.ringFn != nil {
			return d.ringFn()
		}
		return d.ring
	}
	var r []tview.Primitive
	for _, b := range t.nav {
		r = append(r, b)
	}
	if t.body.GetItemCount() > 0 {
		if _, _, w, _ := t.sidebar.GetRect(); w > 0 {
			r = append(r, t.sideButtons...)
			r = append(r, t.search, t.stackTable)
		}
	}
	r = append(r, t.activity.focusables()...)
	if t.current != nil {
		r = append(r, t.current.focusables()...)
	}
	return r
}

// cycle moves the focus to the next or previous enabled item, like Tab in a browser
func (t *tui) cycle(ring []tview.Primitive, forward bool) {
	var usable []tview.Primitive
	for _, p := range ring {
		if b, ok := p.(*tview.Button); ok && b.IsDisabled() {
			continue
		}
		if _, _, w, h := p.GetRect(); w == 0 || h == 0 {
			continue
		}
		usable = append(usable, p)
	}
	if len(usable) == 0 {
		return
	}
	focus := t.app.GetFocus()
	i := slices.IndexFunc(usable, func(p tview.Primitive) bool { return p == focus || p.HasFocus() })
	switch {
	case i < 0:
		i = 0
	case forward:
		i = (i + 1) % len(usable)
	default:
		i = (i - 1 + len(usable)) % len(usable)
	}
	t.app.SetFocus(usable[i])
}

// leave runs then, after asking whether to drop unsaved changes in the editor
func (t *tui) leave(then func()) {
	if t.editor != nil && t.editor.dirty() {
		t.confirm("Discard the unsaved changes to "+t.editor.path+"?", then)
		return
	}
	then()
}

// navigate goes to a page, like following a link in the web UI
func (t *tui) navigate(route string) {
	if route != t.route {
		t.leave(func() { t.go_(route) })
	}
}

// go_ shows a page; routes are those of the web UI
func (t *tui) go_(route string) {
	if t.current != nil {
		t.current.destroy()
	}
	t.editor = nil
	t.route = route
	for i, b := range t.nav {
		buttonKinds[b] = btnNav
		if t.navRoutes[i] == route {
			buttonKinds[b] = btnNavActive
		}
	}
	switch {
	case route == "/resources":
		t.current = newResourcesPage(t)
	case route == "/secrets":
		t.current = newSecretsPage(t)
	case route == "/images":
		t.current = newImagesPage(t)
	case route == "/mcp":
		t.current = newMCPPage(t)
	case strings.HasPrefix(route, "/stack/"):
		if st := t.stack(strings.TrimPrefix(route, "/stack/")); st != nil {
			t.current = newStackPage(t, st)
		} else {
			t.current = newNotePage("This stack no longer exists. Press Esc to go back.")
		}
	default:
		t.current = newOverviewPage(t)
	}
	t.content.Clear().AddItem(t.current, 0, 1, true)
	t.renderSidebar()
	// The stack list keeps the focus when a stack opens, as after a click in the web UI's list
	t.app.SetFocus(t.stackTable)
	if route == "/" || strings.HasPrefix(route, "/stack/") {
		return
	}
	for _, p := range t.current.focusables() {
		if b, ok := p.(*tview.Button); !ok || !b.IsDisabled() {
			t.app.SetFocus(p)
			break
		}
	}
}

func (t *tui) stack(id string) *stackView {
	for i := range t.stacks {
		if t.stacks[i].ID == id {
			return &t.stacks[i]
		}
	}
	return nil
}

func (t *tui) renderSidebar() {
	filter := strings.ToLower(t.search.GetText())
	t.shown = nil
	for _, s := range t.stacks {
		if strings.Contains(strings.ToLower(s.Name), filter) {
			t.shown = append(t.shown, s)
		}
	}
	tb := t.stackTable
	tb.Clear()
	selected := -1
	for i, s := range t.shown {
		n := 0
		for _, f := range s.Files {
			if f.Unit != "" {
				n++
			}
		}
		extra := ""
		if s.AutoUpdate != "none" {
			extra = "auto: " + s.AutoUpdate + " "
		}
		if strings.HasPrefix(s.ID, "d/") {
			extra += "▸ "
		}
		name := tview.NewTableCell(dot(s.State) + " " + esc(s.Name)).SetExpansion(1).SetMaxWidth(18)
		count := tview.NewTableCell(muted(extra+fmt.Sprint(n)) + " ").SetAlign(tview.AlignRight)
		if t.route == "/stack/"+s.ID {
			// The open stack, highlighted as in the web UI's list
			selected = i
			for _, c := range []*tview.TableCell{name, count} {
				c.SetBackgroundColor(th.chipBg).SetAttributes(tcell.AttrBold)
				if !th.rich {
					c.SetBackgroundColor(tcell.ColorDefault).SetTextColor(th.accent).SetAttributes(tcell.AttrBold | tcell.AttrUnderline)
				}
			}
		}
		tb.SetCell(i, 0, name)
		tb.SetCell(i, 1, count)
	}
	if len(t.shown) == 0 {
		msg := "No Quadlet files yet"
		if len(t.stacks) > 0 {
			msg = "No matches"
		}
		tb.SetCell(0, 0, tview.NewTableCell(th.tMuted+msg+"[-]"))
	}
	if selected >= 0 {
		tb.Select(selected, 0)
	} else if r, _ := tb.GetSelection(); r >= max(len(t.shown), 1) {
		tb.Select(0, 0)
	}
}

func (t *tui) renderBanner() {
	var b strings.Builder
	if t.loadErr != "" {
		b.WriteString(th.tBad + esc(t.loadErr) + "[-]\n")
	}
	if t.me.Journal != "" {
		b.WriteString(th.tWarn + esc(t.me.Journal) + "[-]\n")
	}
	for _, w := range t.warnings {
		b.WriteString(th.tBad + esc(w) + "[-]\n")
	}
	t.banner.setTagged(b.String())
}

/* Data */

func (t *tui) loadStacks() {
	var r struct {
		Stacks    []stackView
		Resources []resourceInfo
		Warnings  []string
	}
	err := t.api.call(http.MethodGet, "/api/stacks", nil, &r)
	t.ui(func() {
		if err != nil {
			t.loadErr = err.Error()
		} else {
			t.loadErr, t.stacks, t.resources, t.warnings = "", r.Stacks, r.Resources, r.Warnings
		}
		t.renderSidebar()
		t.renderBanner()
		if t.current != nil {
			t.current.update()
		}
	})
}

func (t *tui) loadSecrets() {
	var ss []secretInfo
	if t.api.call(http.MethodGet, "/api/secrets", nil, &ss) == nil {
		t.ui(func() { t.secrets = ss })
	}
}

// loadOps reads Activity; it reports whether an action finished since the last read
func (t *tui) loadOps() bool {
	var ops []Operation
	err := t.api.call(http.MethodGet, "/api/operations", nil, &ops)
	finished := false
	done := make(chan struct{})
	t.ui(func() {
		defer close(done)
		if err != nil {
			t.opsErr = "Cannot update action status. Actions may still be running: " + err.Error()
		} else {
			for _, op := range ops {
				if !isActive(op) && slices.ContainsFunc(t.ops, func(o Operation) bool { return o.ID == op.ID && isActive(o) }) {
					finished = true
				}
			}
			t.ops, t.opsErr = ops, ""
		}
		t.activity.render()
		if t.current != nil {
			t.current.update()
		}
	})
	<-done
	return finished
}

func (t *tui) anyActive() bool { return slices.ContainsFunc(t.ops, isActive) }

// poll refreshes like the web UI: Activity every second while something runs, else every
// five seconds, and the stacks every five seconds or when an action finished
func (t *tui) poll() {
	for tick := 1; ; tick++ {
		time.Sleep(time.Second)
		active := false
		t.ui(func() { active = t.anyActive() })
		finished := false
		if active || tick%5 == 0 {
			finished = t.loadOps()
		}
		if finished || tick%5 == 0 {
			t.refresh()
		}
	}
}

// refresh reloads the stacks unless that is already happening
func (t *tui) refresh() {
	if t.refreshing.TryLock() {
		defer t.refreshing.Unlock()
		t.loadStacks()
	}
}

// ui runs f on the UI goroutine and waits for it. Only background goroutines call it.
func (t *tui) ui(f func()) {
	done := make(chan struct{})
	t.app.QueueUpdateDraw(func() {
		defer close(done)
		f()
	})
	<-done
}

// async runs work in the background and then done on the UI goroutine, like an awaited fetch
func (t *tui) async(work func() error, done func(error)) {
	go func() {
		err := work()
		t.app.QueueUpdateDraw(func() { done(err) })
	}()
}

/* Dialogs */

// opaque clears its area before drawing, so a dialog hides the page under it. A Flex alone
// draws only its items, and the terminal's own background is kept for the theme.
type opaque struct{ *tview.Flex }

func (o opaque) Draw(screen tcell.Screen) {
	bg := th.bg
	if cards[o.Flex] {
		bg = panelColor(o.Flex)
	}
	fill(screen, o, bg)
	o.Flex.Draw(screen)
}

func (t *tui) openDialog(name string, p *tview.Flex, w, h int, ring []tview.Primitive, onClose func()) *dialog {
	d := &dialog{name: name, ring: ring}
	focusBefore := t.app.GetFocus()
	d.close = func() {
		t.pages.RemovePage(name)
		t.dialogs = slices.DeleteFunc(t.dialogs, func(x *dialog) bool { return x == d })
		if onClose != nil {
			onClose()
		}
		t.app.SetFocus(focusBefore)
	}
	box := opaque{p}
	frame := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().AddItem(nil, 0, 1, false).AddItem(box, w, 0, true).AddItem(nil, 0, 1, false), h, 0, true).
		AddItem(nil, 0, 1, false)
	if w <= 0 || h <= 0 {
		frame = tview.NewFlex().AddItem(box, 0, 1, true)
		frame.SetBorderPadding(1, 1, 2, 2)
	}
	t.dialogs = append(t.dialogs, d)
	var page tview.Primitive = frame
	if w <= 0 || h <= 0 {
		page = opaque{frame}
	}
	t.pages.AddPage(name, page, true, true)
	if len(ring) > 0 {
		t.app.SetFocus(ring[0])
	} else {
		t.app.SetFocus(p)
	}
	return d
}

// boxed makes p a dialog panel
func boxed(p *tview.Flex, title string) *tview.Flex {
	card(p, title)
	raised[p] = true
	p.SetBorderPadding(1, 0, 2, 2)
	return p
}

// choose asks a question; chosen gets the index of the button, and is not called on Esc
func (t *tui) choose(msg string, buttons []string, chosen func(int)) {
	var d *dialog
	var btns []tview.Primitive
	for i, label := range buttons {
		kind := btnNormal
		if i == 0 {
			kind = btnPrimary
		}
		btns = append(btns, button(label, kind, func() {
			d.close()
			chosen(i)
		}))
	}
	// The main button on the right, as in the web UI's dialogs
	items := []tview.Primitive{nil}
	for i := len(btns) - 1; i >= 0; i-- {
		items = append(items, btns[i])
	}
	box := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(text(esc(msg)).SetScrollable(true), 0, 1, false).
		AddItem(nil, 1, 0, false).
		AddItem(row(items...), 1, 0, false)
	boxed(box, "Quadstack")
	d = t.openDialog(fmt.Sprintf("choose-%d", len(t.dialogs)), box, 76, min(lines(msg, 70)+6, 30), btns, nil)
}

func (t *tui) confirm(msg string, yes func()) {
	t.choose(msg, []string{"OK", "Cancel"}, func(i int) {
		if i == 0 {
			yes()
		}
	})
}

func (t *tui) alert(msg string) {
	t.choose(msg, []string{"OK"}, func(int) {})
}

// prompt asks for one line of text, like the browser's prompt()
func (t *tui) prompt(msg, value string, ok func(string)) {
	name := fmt.Sprintf("prompt-%d", len(t.dialogs))
	in := tview.NewInputField().SetText(value).SetFieldWidth(0)
	in.SetFieldStyle(tcell.StyleDefault.Underline(true))
	var d *dialog
	submit := func() {
		v := in.GetText()
		d.close()
		ok(v)
	}
	in.SetDoneFunc(func(k tcell.Key) {
		if k == tcell.KeyEnter {
			submit()
		}
	})
	okB := button("OK", btnPrimary, submit)
	cancel := button("Cancel", btnNormal, func() { d.close() })
	box := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(text(esc(msg)), lines(msg, 64), 0, false).
		AddItem(nil, 1, 0, false).
		AddItem(in, 1, 0, true).
		AddItem(nil, 1, 0, false).
		AddItem(row(nil, cancel, okB), 1, 0, false)
	boxed(box, "Quadstack")
	d = t.openDialog(name, box, 72, lines(msg, 64)+7, []tview.Primitive{in, cancel, okB}, nil)
}

// textDialog shows long text, such as a generated unit
func (t *tui) textDialog(title, body string) {
	tv := text(esc(body)).SetScrollable(true).SetWrap(false)
	var d *dialog
	closeB := button("Close", btnNormal, func() { d.close() })
	box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(tv, 0, 1, true).AddItem(row(nil, closeB), 1, 0, false)
	boxed(box, title)
	d = t.openDialog("text", box, 0, 0, []tview.Primitive{tv, closeB}, nil)
}

/* Activity */

type activityPanel struct {
	*panelBox
	t        *tui
	parent   *tview.Flex
	head     *tview.TextView
	list     *tview.TextView
	reload   *tview.Button
	toggle   *tview.Button
	expanded bool
	reloadE  string
}

func newActivity(t *tui, parent *tview.Flex) *activityPanel {
	a := &activityPanel{t: t, parent: parent, head: text(""), list: text("")}
	a.list.SetScrollable(true)
	a.reload = button("Reload systemd", btnGhost, a.reloadSystemd)
	a.head.SetWrap(false)
	a.toggle = button("Show all", btnGhost, func() {
		a.expanded = !a.expanded
		a.render()
	})
	a.panelBox = panel("")
	a.AddItem(row(a.head, a.reload, a.toggle), 1, 0, false).
		AddItem(a.list, 0, 1, false)
	return a
}

func (a *activityPanel) focusables() []tview.Primitive {
	return []tview.Primitive{a.reload, a.toggle, a.list}
}

func (a *activityPanel) reloadSystemd() {
	a.reloadE = ""
	a.t.async(func() error {
		_, err := a.t.api.tracked(http.MethodPost, "/api/reload", nil)
		return err
	}, func(err error) {
		if err != nil {
			a.reloadE = err.Error()
		}
		a.render()
		go a.t.refresh()
	})
}

func elapsed(start time.Time, end *time.Time) string {
	until := time.Now()
	if end != nil {
		until = *end
	}
	s := int(max(0, until.Sub(start).Seconds()))
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm %ds", s/60, s%60)
}

func failedState(s string) bool {
	return s == "failed" || s == "timed_out" || s == "cancelled" || s == "unknown"
}

func (a *activityPanel) render() {
	t := a.t
	ops := t.ops
	active := 0
	for _, op := range ops {
		if isActive(op) {
			active++
		}
	}
	head := "[::b]Activity[::-]"
	if active > 0 {
		head += fmt.Sprintf("  "+th.tWarn+"%d pending[-]", active)
	} else if len(ops) > 0 {
		head += "  " + th.tMuted + "Latest: " + strings.ReplaceAll(ops[0].State, "_", " ") + "[-]"
	}
	a.head.SetText(head)
	a.reload.SetDisabled(active > 0)
	toggle := map[bool]string{true: "Show recent", false: "Show all"}[a.expanded]
	if len(ops) == 0 {
		toggle = ""
	}
	setLabel(a.toggle, toggle)
	a.toggle.SetDisabled(len(ops) == 0)

	var b strings.Builder
	for _, e := range []string{t.opsErr, t.warning, a.reloadE} {
		if e != "" {
			b.WriteString(th.tBad + esc(e) + "[-]\n")
		}
	}
	shown := ops
	if !a.expanded && len(shown) > 5 {
		shown = shown[:5]
	}
	for i, op := range shown {
		start := op.Created
		if op.Started != nil {
			start = *op.Started
		}
		fmt.Fprintf(&b, "%s %s  [::b]%s[::-]  "+th.tMuted+"%s[-]\n", dot(opBadge(op.State)), esc(op.Label), strings.ReplaceAll(op.State, "_", " "), elapsed(start, op.Finished))
		// Only active actions and the latest failure open by themselves, as in the web UI
		open := a.expanded || isActive(op) || (i == 0 && failedState(op.State))
		if !open {
			continue
		}
		if op.State == "queued" {
			b.WriteString("    " + th.tMuted + "Waiting for another action. No command has been sent yet.[-]\n")
		}
		if op.Error != "" && !slices.ContainsFunc(op.Steps, func(s OperationStep) bool { return s.Error != "" }) {
			b.WriteString("    " + th.tBad + esc(op.Error) + "[-]\n")
		}
		if isActive(op) {
			b.WriteString("    " + th.tMuted + "Deadline: " + op.Deadline.Local().Format("15:04:05") + ". Leaving this page or quitting does not cancel the action.[-]\n")
		}
		if op.Started != nil && (op.State == "timed_out" || op.State == "cancelled" || op.State == "unknown") {
			b.WriteString("    " + th.tBad + "Observation ended. An already-submitted systemd job or container command may still be running; check its state and logs before retrying.[-]\n")
		}
		for _, s := range op.Steps {
			d := ""
			if s.Started != nil {
				d = elapsed(*s.Started, s.Finished)
			}
			fmt.Fprintf(&b, "    %s %s  %s  "+th.tMuted+"%s[-]\n", dot(opBadge(s.State)), esc(s.Name), strings.ReplaceAll(s.State, "_", " "), d)
			if s.Error != "" {
				b.WriteString("      " + th.tBad + esc(s.Error) + "[-]\n")
			}
			if s.Detail != "" {
				detail := strings.Split(strings.TrimRight(s.Detail, "\n"), "\n")
				if len(detail) > 6 && !a.expanded {
					detail = detail[len(detail)-6:]
				}
				for _, l := range detail {
					b.WriteString("      " + th.tMuted + esc(l) + "[-]\n")
				}
			}
		}
	}
	a.list.SetText(strings.TrimRight(b.String(), "\n"))
	a.fit()
}

func (a *activityPanel) fit() {
	_, _, w, _ := a.parent.GetInnerRect()
	n := 0
	if s := a.list.GetText(false); s != "" {
		n = lines(s, max(w-4, 40))
	}
	h := min(n, 8)
	if a.expanded {
		_, _, _, ph := a.parent.GetInnerRect()
		h = max(min(n, ph-12), 1)
	}
	a.parent.ResizeItem(a, h+3, 0)
}

/* Logs and shells */

// follow streams the journal of units into a text view until cancel is called
func (t *tui) follow(tv *tview.TextView, units []string) (cancel func()) {
	ctx, stop := context.WithCancel(context.Background())
	// Following the end keeps the newest lines in view until the reader scrolls up
	tv.Clear().ScrollToEnd()
	args, err := journalArgs(units)
	if err != nil {
		fmt.Fprintf(tv, th.tBad+"%s[-]\n", esc(err.Error()))
		return stop
	}
	go func() {
		cmd := exec.CommandContext(ctx, "journalctl", args...)
		cmd.Env = append(os.Environ(), "SYSTEMD_COLORS=1")
		w := &lineWriter{to: tview.ANSIWriter(tv), stopped: ctx.Err}
		cmd.Stdout, cmd.Stderr = w, w
		err := cmd.Run()
		w.flush()
		if ctx.Err() != nil {
			return
		}
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			fmt.Fprintf(tv, th.tBad+"%s[-]\n", esc(err.Error()))
			code = -1
		}
		fmt.Fprintf(tv, th.tMuted+"[process exited with code %d][-]\n", code)
	}()
	return stop
}

// lineWriter hands on whole lines with tview's style tags escaped, so log text cannot style itself
type lineWriter struct {
	to      io.Writer
	stopped func() error // set once the view shows something else
	partial []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	if w.stopped() != nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	if i := bytes.LastIndexByte(w.partial, '\n'); i >= 0 {
		w.to.Write([]byte(tview.Escape(string(w.partial[:i+1]))))
		w.partial = append(w.partial[:0], w.partial[i+1:]...)
	}
	return len(p), nil
}

func (w *lineWriter) flush() {
	if len(w.partial) > 0 && w.stopped() == nil {
		w.to.Write([]byte(tview.Escape(string(w.partial)) + "\n"))
		w.partial = nil
	}
}

// shell suspends the TUI and attaches the terminal to a shell inside a container
func (t *tui) shell(container string) {
	if !t.srv.cfg.Terminal {
		t.alert("The terminal is disabled (QUADSTACK_TERMINAL=false).")
		return
	}
	if !containerRe.MatchString(container) {
		t.alert("Invalid container name.")
		return
	}
	var err error
	t.app.Suspend(func() { err = attachShell(t.srv.podman, container) })
	if err != nil {
		t.alert("Shell: " + err.Error())
	}
}

func (t *tui) newStack() {
	t.prompt("Name of the new stack (a folder in the Quadlet directory):", "", func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		var r struct{ ID string }
		t.async(func() error {
			if err := t.api.call(http.MethodPost, "/api/stacks", map[string]string{"name": name}, &r); err != nil {
				return err
			}
			t.refresh()
			return nil
		}, func(err error) {
			if err != nil {
				t.alert(err.Error())
				return
			}
			t.go_("/stack/" + r.ID)
		})
	})
}
