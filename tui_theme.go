package main

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// The TUI's look follows the web UI's dark theme (web/src/app.css): a dark page, panels a shade
// lighter, the same accent and status colours, and buttons that look like buttons. Terminals with
// fewer than 256 colours, such as the Linux console, get the same layout in their basic colours.

type theme struct {
	rich                                 bool // the web UI's colours; otherwise the terminal's basic ones
	bg, panel, panel2, border, text      tcell.Color
	muted, accent, ok, warn, bad, idle   tcell.Color
	chipBg, chipFg, primaryBg, primaryFg tcell.Color
	focusBg, focusFg                     tcell.Color
	// Style tags for colour in text, e.g. th.tMuted + "note[-]"
	tMuted, tAccent, tOK, tWarn, tBad, tIdle string
}

var th theme

func setTheme(colors int) {
	if colors >= 256 {
		th = theme{
			rich: true,
			bg:   rgb(0x0f1114), panel: rgb(0x181b20), panel2: rgb(0x20242b), border: rgb(0x2b3038),
			text: rgb(0xe3e6eb), muted: rgb(0x8d95a3), accent: rgb(0x6b8eff),
			ok: rgb(0x3cc47c), warn: rgb(0xe0a82e), bad: rgb(0xf06464), idle: rgb(0x6b7280),
			chipBg: rgb(0x2b3038), chipFg: rgb(0xe3e6eb), primaryBg: rgb(0x6b8eff), primaryFg: rgb(0x0b0d10),
			focusBg: rgb(0xe3e6eb), focusFg: rgb(0x0b0d10),
			tMuted: "[#8d95a3]", tAccent: "[#6b8eff]", tOK: "[#3cc47c]", tWarn: "[#e0a82e]", tBad: "[#f06464]", tIdle: "[#6b7280]",
		}
	} else {
		// Colours that stay readable on dark and light terminals; blue text is not, so links are teal
		th = theme{
			bg: tcell.ColorDefault, panel: tcell.ColorDefault, panel2: tcell.ColorDefault, border: tcell.ColorGray,
			text: tcell.ColorDefault, muted: tcell.ColorGray, accent: tcell.ColorTeal,
			ok: tcell.ColorGreen, warn: tcell.ColorOlive, bad: tcell.ColorRed, idle: tcell.ColorGray,
			chipBg: tcell.ColorSilver, chipFg: tcell.ColorBlack, primaryBg: tcell.ColorNavy, primaryFg: tcell.ColorWhite,
			focusBg: tcell.ColorTeal, focusFg: tcell.ColorBlack,
			tMuted: "[gray]", tAccent: "[teal]", tOK: "[green]", tWarn: "[olive]", tBad: "[red]", tIdle: "[gray]",
		}
	}
	tview.Styles.PrimitiveBackgroundColor = tcell.ColorDefault // text is drawn on its box's background
	tview.Styles.ContrastBackgroundColor = th.panel2
	tview.Styles.MoreContrastBackgroundColor = th.border
	tview.Styles.PrimaryTextColor = th.text
	tview.Styles.SecondaryTextColor = th.accent
	tview.Styles.TertiaryTextColor = th.ok
	tview.Styles.BorderColor = th.border
	tview.Styles.TitleColor = th.text
	tview.Styles.GraphicsColor = th.border
	tview.Styles.InverseTextColor = th.focusFg
	tview.Styles.ContrastSecondaryTextColor = th.muted
	// One line style for borders, focused or not; the focused panel's border takes the accent colour
	b := &tview.Borders
	b.HorizontalFocus, b.VerticalFocus = b.Horizontal, b.Vertical
	b.TopLeftFocus, b.TopRightFocus, b.BottomLeftFocus, b.BottomRightFocus = b.TopLeft, b.TopRight, b.BottomLeft, b.BottomRight
}

func rgb(v int32) tcell.Color { return tcell.NewHexColor(v) }

// stateColor is the colour tag of a status dot, as in the web UI
func stateColor(state string) string {
	switch state {
	case "running", "succeeded":
		return th.tOK
	case "failed", "timed_out", "cancelled", "unknown_failed":
		return th.tBad
	case "partial", "busy", "unknown", "queued":
		return th.tWarn
	}
	return th.tIdle
}

func dot(state string) string { return stateColor(state) + "●[-]" }

func muted(s string) string { return th.tMuted + s + "[-]" }

/* Buttons */

const (
	btnNormal = iota
	btnPrimary
	btnDanger // red text, like the web UI's danger ghost buttons
	btnGhost  // accent text, like a link
	btnBrand  // the header's product name
	btnNav    // a header link
	btnNavActive
)

var buttonKinds = map[*tview.Button]int{}

// button is a web UI button: a filled chip for normal and primary buttons, coloured text for ghost ones
func button(label string, kind int, onClick func()) *tview.Button {
	b := tview.NewButton("").SetSelectedFunc(onClick)
	buttonKinds[b] = kind
	setLabel(b, label)
	styleButton(b, th.bg)
	return b
}

// setLabel sets a button's label with the padding of its kind; an empty label hides the button
func setLabel(b *tview.Button, label string) {
	if label != "" && buttonKinds[b] != btnBrand {
		label = " " + label + " "
	}
	b.SetLabel(label)
}

func styleButton(b *tview.Button, bg tcell.Color) {
	s := tcell.StyleDefault
	disabled := s.Foreground(th.idle).Background(bg)
	switch buttonKinds[b] {
	case btnPrimary:
		s = s.Foreground(th.primaryFg).Background(th.primaryBg).Bold(true)
		if th.rich {
			disabled = disabled.Background(th.panel2)
		}
	case btnNormal:
		s = s.Foreground(th.chipFg).Background(th.chipBg)
		if th.rich {
			disabled = disabled.Background(th.panel2)
		}
	case btnDanger:
		s = s.Foreground(th.bad).Background(bg)
	case btnBrand:
		s = s.Foreground(th.text).Background(bg).Bold(true)
	case btnNav:
		s = s.Foreground(th.text).Background(bg)
	case btnNavActive:
		s = s.Foreground(th.accent).Background(bg).Bold(true).Underline(true)
	default:
		s = s.Foreground(th.accent).Background(bg)
	}
	b.SetStyle(s)
	b.SetDisabledStyle(disabled)
	b.SetActivatedStyle(tcell.StyleDefault.Foreground(th.focusFg).Background(th.focusBg).Bold(true))
}

func width(b *tview.Button) int { return tview.TaggedStringWidth(b.GetLabel()) }

/* Panels */

// cards are the primitives drawn as the web UI's panels: a lighter background and a border.
// raised ones are dialogs, a shade lighter still, so they stand out from the page under them.
var cards, raised = map[tview.Primitive]bool{}, map[tview.Primitive]bool{}

// panelColor is the background of a card
func panelColor(p tview.Primitive) tcell.Color {
	if raised[p] {
		return th.panel2
	}
	return th.panel
}

type boxLike interface {
	tview.Primitive
	SetBorder(bool) *tview.Box
	SetBorderPadding(top, bottom, left, right int) *tview.Box
	SetTitle(string) *tview.Box
	SetTitleAlign(int) *tview.Box
}

// card makes p a panel with an optional title
func card[T boxLike](p T, title string) T {
	p.SetBorder(true)
	p.SetBorderPadding(0, 0, 1, 1)
	if title != "" {
		p.SetTitle(" " + title + " ").SetTitleAlign(tview.AlignLeft)
	}
	cards[p] = true
	return p
}

// panelBox is a Flex drawn as a panel. A Flex alone draws only its items, so the panel's
// background is filled here.
type panelBox struct{ *tview.Flex }

func panel(title string) *panelBox {
	p := &panelBox{tview.NewFlex().SetDirection(tview.FlexRow)}
	card(p, title)
	return p
}

// bar is a panel without a border, such as the header and the sidebar
func bar() *panelBox {
	p := &panelBox{tview.NewFlex().SetDirection(tview.FlexRow)}
	cards[p] = true
	return p
}

func (p *panelBox) Draw(screen tcell.Screen) {
	fill(screen, p, th.panel)
	p.Flex.Draw(screen)
}

func fill(screen tcell.Screen, p tview.Primitive, bg tcell.Color) {
	x, y, w, h := p.GetRect()
	style := tcell.StyleDefault.Background(bg).Foreground(th.text)
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			screen.SetContent(i, j, ' ', nil, style)
		}
	}
}

// rule is a horizontal or vertical line, like the web UI's header and sidebar borders
type rule struct {
	*tview.Box
	vertical bool
}

func newRule(vertical bool) *rule { return &rule{Box: tview.NewBox(), vertical: vertical} }

func (r *rule) Draw(screen tcell.Screen) {
	x, y, w, h := r.GetRect()
	style := tcell.StyleDefault.Foreground(th.border).Background(th.bg)
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			ch := tview.Borders.Horizontal
			if r.vertical {
				ch = tview.Borders.Vertical
			}
			screen.SetContent(i, j, ch, nil, style)
		}
	}
}

/* Tables */

type selectMode struct{ rows, cols bool }

var tableModes = map[*tview.Table]selectMode{}

// newTable is a table whose selection shows only while it has the focus, like a focus ring.
// A click selects even while the table has no focus.
func newTable(rows, cols bool) *tview.Table {
	tb := tview.NewTable().SetSelectable(rows, cols)
	tableModes[tb] = selectMode{rows, cols}
	tb.SetMouseCapture(func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if a == tview.MouseLeftDown || a == tview.MouseLeftClick {
			tb.SetSelectable(rows, cols)
		}
		return a, ev
	})
	return tb
}

/* Painting */

// paint gives every primitive under p the background it sits on, the page's or a panel's, and
// the focus look, before each draw. tview widgets otherwise draw the terminal's background.
func paint(p tview.Primitive, bg tcell.Color) {
	if p == nil {
		return
	}
	if o, ok := p.(opaque); ok {
		p = o.Flex
	}
	if cards[p] {
		bg = panelColor(p)
		if b, ok := p.(interface {
			SetBorderColor(tcell.Color) *tview.Box
			SetTitleColor(tcell.Color) *tview.Box
		}); ok {
			c := th.border
			if p.HasFocus() {
				c = th.accent
			}
			b.SetBorderColor(c)
			b.SetTitleColor(th.text)
		}
	}
	if b, ok := p.(interface {
		SetBackgroundColor(tcell.Color) *tview.Box
	}); ok {
		b.SetBackgroundColor(bg)
	}
	switch v := p.(type) {
	case *tview.Button:
		styleButton(v, bg)
	case *tview.TextView:
		v.SetTextStyle(tcell.StyleDefault.Foreground(th.text).Background(bg))
	case *message:
		v.SetTextStyle(tcell.StyleDefault.Foreground(th.text).Background(bg))
	case *tview.TextArea:
		if !cards[v] {
			bg = fieldColor(bg) // a field in a form; the editor is a panel of its own
			v.SetBackgroundColor(bg)
		}
		v.SetTextStyle(tcell.StyleDefault.Foreground(th.text).Background(bg))
		v.SetPlaceholderStyle(tcell.StyleDefault.Foreground(th.muted).Background(bg))
	case *tview.InputField:
		paintInput(v, bg)
	case *tview.DropDown:
		field := tcell.StyleDefault.Foreground(th.text).Background(fieldColor(bg))
		if !th.rich {
			field = field.Underline(true)
		}
		v.SetFieldStyle(field)
		v.SetFocusedStyle(tcell.StyleDefault.Foreground(th.focusFg).Background(th.focusBg))
		v.SetLabelStyle(tcell.StyleDefault.Foreground(th.muted).Background(bg))
		v.SetListStyles(tcell.StyleDefault.Foreground(th.chipFg).Background(th.chipBg), tcell.StyleDefault.Foreground(th.focusFg).Background(th.focusBg))
	case *tview.Table:
		paintTable(v, bg)
	case *unitsTable:
		paintTable(v.Table, bg)
	case *tview.Form:
		v.SetFieldBackgroundColor(fieldColor(bg)).SetFieldTextColor(th.text).SetLabelColor(th.muted)
		v.SetButtonStyle(tcell.StyleDefault.Foreground(th.chipFg).Background(th.chipBg))
		v.SetButtonActivatedStyle(tcell.StyleDefault.Foreground(th.focusFg).Background(th.focusBg).Bold(true))
		for i := 0; i < v.GetFormItemCount(); i++ {
			paint(v.GetFormItem(i), bg)
		}
	case *tview.Pages:
		for _, name := range v.GetPageNames(false) {
			paint(v.GetPage(name), bg)
		}
	}
	if c, ok := p.(interface {
		GetItemCount() int
		GetItem(int) tview.Primitive
	}); ok {
		for i := 0; i < c.GetItemCount(); i++ {
			paint(c.GetItem(i), bg)
		}
	}
}

func paintInput(in *tview.InputField, bg tcell.Color) {
	field := fieldColor(bg)
	style := tcell.StyleDefault.Foreground(th.text).Background(field)
	if !th.rich {
		style = style.Underline(true)
	}
	in.SetFieldStyle(style)
	in.SetPlaceholderStyle(style.Foreground(th.muted))
	in.SetLabelStyle(tcell.StyleDefault.Foreground(th.muted).Background(bg))
}

// fieldColor is the background of an input on bg: a shade lighter, like the web UI's inputs
func fieldColor(bg tcell.Color) tcell.Color {
	switch {
	case !th.rich:
		return bg
	case bg == th.panel2:
		return th.border
	}
	return th.panel2
}

func paintTable(tb *tview.Table, bg tcell.Color) {
	tb.SetSelectedStyle(tcell.StyleDefault.Foreground(th.focusFg).Background(th.focusBg).Bold(true))
	if m, ok := tableModes[tb]; ok {
		focused := tb.HasFocus()
		tb.SetSelectable(m.rows && focused, m.cols && focused)
	}
}
