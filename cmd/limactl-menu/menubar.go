// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/lima-vm/lima/v2/pkg/limatmpl"
	"github.com/lima-vm/lima/v2/pkg/localpathutil"
	"github.com/lima-vm/lima/v2/pkg/version"
)

// menu is a menu of the menu bar, such as "File".
type menu struct {
	name string
	// key opens the menu with Alt (e.g., Alt+F for File). It is underlined in the menu bar.
	key rune
	// items returns the items of the menu. It is called each time the menu is opened,
	// so that the items can depend on the current view and the selected row.
	items func() []action
}

// newMenus returns the menus of the menu bar.
func (s *State) newMenus() []menu {
	return []menu{
		{"File", 'f', s.fileMenu},
		{"Edit", 'e', s.editMenu},
		{"View", 'v', s.viewMenu},
		{"Help", 'h', s.helpMenu},
	}
}

// fileMenu has the New and Open items of the current view, and Exit.
func (s *State) fileMenu() []action {
	items := s.currentView().fileActions()
	if len(items) > 0 {
		items = append(items, separator)
	}
	return append(items, action{"Exit", s.app.Stop})
}

// editMenu has the actions of the current view for the selected row.
func (s *State) editMenu() []action {
	return s.currentView().actions(s.currentRow())
}

// separator is a line between the items of a menu. It cannot be selected.
var separator = action{}

func (a action) isSeparator() bool { return a.name == "" }

func (s *State) viewMenu() []action {
	items := make([]action, 0, len(s.views)+2)
	for i, v := range s.views {
		mark := "  "
		if i == s.cur {
			mark = "• "
		}
		items = append(items, action{mark + v.title(), func() { s.switchView(i) }})
	}
	return append(items, separator, action{"  Refresh", s.refreshList})
}

func (s *State) helpMenu() []action {
	return []action{
		{"Help", s.showHelp},
		{"About", s.showAbout},
	}
}

// menuBarStarts returns the column of each menu name in the menu bar.
func menuBarStarts(menus []menu) []int {
	starts := make([]int, len(menus))
	x := 1
	for i, m := range menus {
		starts[i] = x
		x += len(m.name) + 2
	}
	return starts
}

// fmtMenuBar returns the text of the menu bar, with the open menu highlighted
// and the Alt key of each menu underlined. open is -1 when no menu is open.
func fmtMenuBar(menus []menu, open int) string {
	var b strings.Builder
	b.WriteString(" ")
	for i, m := range menus {
		name := m.name
		if k := strings.IndexRune(strings.ToLower(name), m.key); k >= 0 {
			name = name[:k] + "[::u]" + name[k:k+1] + "[::U]" + name[k+1:]
		}
		if i == open {
			fmt.Fprintf(&b, "[::r] %s [::-]", name)
		} else {
			fmt.Fprintf(&b, " %s ", name)
		}
	}
	return b.String()
}

// menuAt returns the index of the menu at the given column of the menu bar, or -1.
func menuAt(menus []menu, x int) int {
	for i, start := range menuBarStarts(menus) {
		if x >= start && x < start+len(menus[i].name)+2 {
			return i
		}
	}
	return -1
}

// isClick returns true for a left click. A quick second click is reported as a
// double click, which is also treated as a click.
func isClick(a tview.MouseAction) bool {
	return a == tview.MouseLeftClick || a == tview.MouseLeftDoubleClick
}

// newMenuBar returns the menu bar shown at the top of the main screen.
func (s *State) newMenuBar() *tview.TextView {
	bar := tview.NewTextView().SetDynamicColors(true)
	bar.SetText(fmtMenuBar(s.menus, -1))
	// The mouse events over the menu bar are consumed, so that a click does not move
	// the focus to the menu bar, where the shortcut keys do not work.
	// A Flex passes every mouse event to all its items, so the others must be passed on.
	bar.SetMouseCapture(func(a tview.MouseAction, e *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		x, y := e.Position()
		if !bar.InRect(x, y) {
			return a, e
		}
		if isClick(a) {
			bx, _, _, _ := bar.GetRect()
			if i := menuAt(s.menus, x-bx); i >= 0 {
				s.openMenu(i)
			}
		}
		return tview.MouseConsumed, nil
	})
	return bar
}

// openMenu opens the i-th menu of the menu bar as a dropdown over the main screen.
func (s *State) openMenu(i int) {
	menus := s.menus
	i = (i + len(menus)) % len(menus)
	s.openMenuName = menus[i].name
	s.menuBar.SetText(fmtMenuBar(menus, i))

	items := menus[i].items()
	if len(items) == 0 {
		items = []action{{"(No actions)", nil}}
	}

	dropdown := tview.NewList().
		SetSelectedStyle(tcell.StyleDefault.Reverse(true)).
		SetHighlightFullLine(true).
		SetMainTextColor(cTxt).
		ShowSecondaryText(false)
	dropdown.SetBorder(true).SetBorderColor(cBord)
	width := menuWidth(items)
	for _, a := range items {
		if a.isSeparator() {
			dropdown.AddItem(fmt.Sprintf("[%s]%s[-]", cBord.CSS(), strings.Repeat("─", width+2)), "", 0, nil)
			continue
		}
		dropdown.AddItem(" "+a.name+" ", "", 0, func() {
			s.closeMenu()
			if a.fn != nil {
				a.fn()
			}
		})
	}
	// Up and Down skip the separators.
	prev := 0
	dropdown.SetChangedFunc(func(index int, _, _ string, _ rune) {
		if items[index].isSeparator() {
			if index > prev {
				index++
			} else {
				index--
			}
			dropdown.SetCurrentItem(index)
			return
		}
		prev = index
	})
	dropdown.SetDoneFunc(s.closeMenu)
	dropdown.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		switch {
		case e.Key() == tcell.KeyLeft, e.Key() == tcell.KeyBacktab:
			s.openMenu(i - 1)
			return nil
		case e.Key() == tcell.KeyRight, e.Key() == tcell.KeyTab:
			s.openMenu(i + 1)
			return nil
		case e.Rune() == 'j':
			return tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone)
		case e.Rune() == 'k':
			return tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModNone)
		}
		return e
	})

	// The flexes without a background keep the main screen visible around the dropdown.
	row := tview.NewFlex().
		AddItem(nil, menuBarStarts(menus)[i]-1, 0, false).
		AddItem(dropdown, width+4, 0, true).
		AddItem(nil, 0, 1, false)
	overlay := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(nil, 1, 0, false).
		AddItem(row, len(items)+2, 0, true).
		AddItem(nil, 0, 1, false)
	// A click outside the dropdown closes it, and a click on another menu opens that menu.
	overlay.SetMouseCapture(func(a tview.MouseAction, e *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		x, y := e.Position()
		if dropdown.InRect(x, y) {
			if _, iy, _, _ := dropdown.GetInnerRect(); isClick(a) && y >= iy && y-iy < len(items) && items[y-iy].isSeparator() {
				// A click on a separator does nothing.
				return tview.MouseConsumed, nil
			}
			if a == tview.MouseLeftDoubleClick {
				// The list only selects an item on a single click.
				return tview.MouseLeftClick, e
			}
			return a, e
		}
		if !isClick(a) {
			return a, e
		}
		bx, by, _, _ := s.menuBar.GetRect()
		if j := menuAt(menus, x-bx); y == by && j >= 0 && j != i {
			s.openMenu(j)
		} else {
			s.closeMenu()
		}
		return tview.MouseConsumed, nil
	})

	pages := tview.NewPages().
		AddPage("main", s.flex, true, true).
		AddPage("menu", overlay, true, true)
	s.app.SetRoot(pages, true).SetFocus(dropdown)
}

// menuWidth returns the width of the widest item in screen columns.
func menuWidth(items []action) int {
	width := 0
	for _, a := range items {
		width = max(width, tview.TaggedStringWidth(a.name))
	}
	return width
}

// closeMenu closes the open menu and goes back to the main screen.
func (s *State) closeMenu() {
	s.openMenuName = ""
	s.menuBar.SetText(fmtMenuBar(s.menus, -1))
	s.backToList()
}

// menuKey returns the index of the menu opened by the Alt key event, or -1.
func menuKey(menus []menu, e *tcell.EventKey) int {
	if e.Key() != tcell.KeyRune || e.Modifiers()&tcell.ModAlt == 0 {
		return -1
	}
	for i, m := range menus {
		if m.key == unicode.ToLower(e.Rune()) {
			return i
		}
	}
	return -1
}

// showOpenTemplate asks for the path of a template file, and creates an instance from it.
func (s *State) showOpenTemplate() {
	s.showInputForm(" Open a template file ", "Open", []inputField{
		{label: "Template file", width: 60, exact: true},
	}, func(values []string) error {
		if strings.TrimSpace(values[0]) == "" {
			return errors.New("the template file must be specified")
		}
		path, err := localpathutil.Expand(values[0])
		if err != nil {
			return err
		}
		// The name is only used for selecting the new instance; limactl validates it.
		name, _ := limatmpl.InstNameFromYAMLPath(path)
		s.backToList()
		s.runCreate(name, func() error {
			return s.runLimactl(nil, "create", path)
		})
		return nil
	})
}

func (s *State) showAbout() {
	text := "limactl menu (EXPERIMENTAL)\n\nVersion: " + strings.TrimPrefix(version.Version, "v")
	if out, err := exec.CommandContext(s.ctx, s.limactl, "--version").Output(); err == nil {
		text += "\n" + strings.TrimSpace(string(out))
	}
	text += "\n\nhttps://lima-vm.io/"
	s.showTextView(" About ", tview.Escape(text))
}
