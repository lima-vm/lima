// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"gotest.tools/v3/assert"
)

// fakeView is a view with fixed rows that records the keys passed to it.
type fakeView struct {
	name    string
	names   []string
	loadErr error
	// next replaces names on the next load, like new data from limactl.
	next  []string
	loads int
	// ctxs is the contexts passed to load.
	ctxs    []context.Context
	keys    []rune
	keyRows []int
	// acted is the rows passed to the action of the Edit menu.
	acted []int
}

func (v *fakeView) title() string { return v.name }

func (v *fakeView) load(ctx context.Context) (func(), error) {
	v.loads++
	v.ctxs = append(v.ctxs, ctx)
	next := v.next
	return func() {
		if next != nil {
			v.names, v.next = next, nil
		}
	}, v.loadErr
}

func (*fakeView) header() string { return "NAME" }

func (v *fakeView) rows() []string { return v.names }

func (v *fakeView) rowKey(i int) string { return v.names[i] }

func (v *fakeView) emptyText() string { return "No " + v.name }

func (*fakeView) selectRow(int) {}

func (v *fakeView) fileActions() []action { return []action{{v.name + "-new", nil}} }

func (v *fakeView) actions(row int) []action {
	return []action{{v.name + "-action", func() { v.acted = append(v.acted, row) }}}
}

func (v *fakeView) handleKey(e *tcell.EventKey, row int) *tcell.EventKey {
	if e.Key() == tcell.KeyRune && e.Rune() == 'x' {
		v.keys = append(v.keys, e.Rune())
		v.keyRows = append(v.keyRows, row)
		return nil
	}
	return e
}

func (v *fakeView) footer() string { return v.name + "-footer" }

func (v *fakeView) help() string { return v.name + "-help" }

// newTestState returns a State with the UI built but not running, showing the first view.
func newTestState(t *testing.T, views ...view) *State {
	t.Helper()
	s := &State{ctx: t.Context(), app: tview.NewApplication()}
	// Load the views at once, rather than in the background.
	s.runAsync = func(work, done func()) {
		work()
		done()
	}
	s.setViews(views...)
	s.buildUI()
	s.loadView("")
	s.app.SetFocus(s.list)
	return s
}

func pressRune(s *State, r rune) *tcell.EventKey {
	return s.handleGlobalKey(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone))
}

func pressKey(s *State, k tcell.Key) *tcell.EventKey {
	return s.handleGlobalKey(tcell.NewEventKey(k, 0, tcell.ModNone))
}

func listTexts(s *State) []string {
	var texts []string
	for i := range s.list.GetItemCount() {
		main, _ := s.list.GetItemText(i)
		texts = append(texts, main)
	}
	return texts
}

func threeViews() (a, b, c *fakeView) {
	return &fakeView{name: "A", names: []string{"a1", "a2", "a3"}},
		&fakeView{name: "B", names: []string{"b1", "b2"}},
		&fakeView{name: "C"}
}

// switchTo switches to the i-th view with the View menu
func switchTo(t *testing.T, s *State, i int) {
	t.Helper()
	s.openMenu(2)
	selectMenuItem(t, s, i)
}

// menuItems returns the items of the open dropdown
func menuItems(t *testing.T, s *State) []string {
	t.Helper()
	dropdown, ok := s.app.GetFocus().(*tview.List)
	assert.Assert(t, ok && dropdown != s.list, "no menu is open")
	var items []string
	for i := range dropdown.GetItemCount() {
		main, _ := dropdown.GetItemText(i)
		if strings.Contains(main, "─") {
			main = "---"
		}
		items = append(items, strings.TrimSpace(main))
	}
	return items
}

// selectMenuItem selects the i-th item of the open dropdown
func selectMenuItem(t *testing.T, s *State, i int) {
	t.Helper()
	dropdown, ok := s.app.GetFocus().(*tview.List)
	assert.Assert(t, ok && dropdown != s.list, "no menu is open")
	dropdown.SetCurrentItem(i)
	dropdown.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(p tview.Primitive) { s.app.SetFocus(p) })
}

// pressMenuKey sends the key to the open dropdown
func pressMenuKey(s *State, k tcell.Key) {
	e := tcell.NewEventKey(k, 0, tcell.ModNone)
	if s.handleGlobalKey(e) == nil {
		return
	}
	dropdown := s.app.GetFocus().(*tview.List)
	if e = dropdown.GetInputCapture()(e); e != nil {
		dropdown.InputHandler()(e, func(p tview.Primitive) { s.app.SetFocus(p) })
	}
}

func TestSwitchViewWithViewMenu(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	assert.DeepEqual(t, listTexts(s), []string{"a1", "a2", "a3"})

	s.openMenu(2)
	assert.DeepEqual(t, menuItems(t, s), []string{"• A", "B", "C", "---", "Refresh"})
	selectMenuItem(t, s, 1)
	assert.Equal(t, s.cur, 1)
	assert.Equal(t, s.app.GetFocus(), s.list, "the menu is closed")
	assert.DeepEqual(t, listTexts(s), []string{"b1", "b2"})

	switchTo(t, s, 2)
	assert.Equal(t, s.cur, 2)
	assert.DeepEqual(t, listTexts(s), []string{"No C"})

	s.openMenu(2)
	assert.DeepEqual(t, menuItems(t, s), []string{"A", "B", "• C", "---", "Refresh"})
}

func TestMenuSkipsSeparator(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.openMenu(2)
	dropdown := s.app.GetFocus().(*tview.List)
	dropdown.SetCurrentItem(2) // C

	pressMenuKey(s, tcell.KeyDown)
	assert.Equal(t, dropdown.GetCurrentItem(), 4, "Down skips the separator to Refresh")
	pressMenuKey(s, tcell.KeyUp)
	assert.Equal(t, dropdown.GetCurrentItem(), 2, "Up skips the separator to C")

	// Enter on Refresh reloads the view.
	pressMenuKey(s, tcell.KeyDown)
	pressMenuKey(s, tcell.KeyEnter)
	assert.Equal(t, s.openMenuName, "")
	assert.Equal(t, a.loads, 2)
}

func TestMenuBarKeys(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)

	assert.Equal(t, s.openMenuName, "", "no menu is open at first")
	assert.Assert(t, pressKey(s, tcell.KeyF9) == nil)
	assert.Equal(t, s.openMenuName, "File")
	assert.DeepEqual(t, menuItems(t, s), []string{"A-new", "---", "Exit"})

	pressMenuKey(s, tcell.KeyRight)
	assert.Equal(t, s.openMenuName, "Edit")
	pressMenuKey(s, tcell.KeyLeft)
	pressMenuKey(s, tcell.KeyLeft)
	assert.Equal(t, s.openMenuName, "Help", "Left wraps around to the last menu")
	assert.DeepEqual(t, menuItems(t, s), []string{"Help", "About"})

	// Tab and Shift+Tab move between the menus, like Right and Left.
	pressMenuKey(s, tcell.KeyTab)
	assert.Equal(t, s.openMenuName, "File")
	pressMenuKey(s, tcell.KeyTab)
	assert.Equal(t, s.openMenuName, "Edit")
	pressMenuKey(s, tcell.KeyBacktab)
	assert.Equal(t, s.openMenuName, "File")

	pressMenuKey(s, tcell.KeyEscape)
	assert.Equal(t, s.openMenuName, "")
	assert.Equal(t, s.app.GetFocus(), s.list)

	// Alt+V opens the View menu, and F9 closes it
	assert.Assert(t, s.handleGlobalKey(tcell.NewEventKey(tcell.KeyRune, 'v', tcell.ModAlt)) == nil)
	assert.Equal(t, s.openMenuName, "View")
	pressMenuKey(s, tcell.KeyF9)
	assert.Equal(t, s.openMenuName, "")
	assert.Equal(t, s.app.GetFocus(), s.list)

	// Alt+Shift+H opens the Help menu
	assert.Assert(t, s.handleGlobalKey(tcell.NewEventKey(tcell.KeyRune, 'H', tcell.ModAlt)) == nil)
	assert.Equal(t, s.openMenuName, "Help")
	pressMenuKey(s, tcell.KeyEscape)

	// Without Alt, the key goes to the view
	assert.Assert(t, pressRune(s, 'v') != nil)
	assert.Equal(t, s.openMenuName, "")
}

func TestEditMenuHasActionsOfCurrentView(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.list.SetCurrentItem(1)

	s.openMenu(1)
	assert.DeepEqual(t, menuItems(t, s), []string{"A-action"})
	selectMenuItem(t, s, 0)
	assert.DeepEqual(t, a.acted, []int{1})

	switchTo(t, s, 2)
	s.openMenu(1)
	assert.DeepEqual(t, menuItems(t, s), []string{"C-action"})
	selectMenuItem(t, s, 0)
	// The view without rows gets -1 as the selected row
	assert.DeepEqual(t, c.acted, []int{-1})
}

func TestEditMenuWithoutActions(t *testing.T) {
	s := newTestState(t, &placeholderView{name: "Placeholder"})
	s.openMenu(1)
	assert.DeepEqual(t, menuItems(t, s), []string{"(No actions)"})
	selectMenuItem(t, s, 0)
	assert.Equal(t, s.app.GetFocus(), s.list)
}

func TestMenuAt(t *testing.T) {
	menus := []menu{{name: "File", key: 'f'}, {name: "Edit", key: 'd'}}
	// The Alt key of each menu is underlined.
	assert.Equal(t, fmtMenuBar(menus, -1), "  [::u]F[::U]ile  E[::u]d[::U]it ")
	assert.Equal(t, fmtMenuBar(menus, 1), "  [::u]F[::U]ile [::r] E[::u]d[::U]it [::-]")
	// " File " is at the columns 1-6, and " Edit " at 7-12
	for x, want := range map[int]int{0: -1, 1: 0, 6: 0, 7: 1, 12: 1, 13: -1} {
		assert.Equal(t, menuAt(menus, x), want, "x=%d", x)
	}
}

func TestMenuBarConsumesMouseEvents(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.menuBar.SetRect(0, 0, 80, 1)
	capture := s.menuBar.GetMouseCapture()
	at := func(x int) *tcell.EventMouse { return tcell.NewEventMouse(x, 0, tcell.Button1, tcell.ModNone) }

	// A press outside the menu names must not move the focus to the menu bar.
	_, e := capture(tview.MouseLeftDown, at(60))
	assert.Assert(t, e == nil)
	_, e = capture(tview.MouseLeftClick, at(60))
	assert.Assert(t, e == nil)
	assert.Equal(t, s.openMenuName, "")

	// The events of the other items are passed on, as a Flex passes every event to all its items.
	_, e = capture(tview.MouseLeftClick, tcell.NewEventMouse(5, 3, tcell.Button1, tcell.ModNone))
	assert.Assert(t, e != nil)
	_, e = capture(tview.MouseScrollDown, tcell.NewEventMouse(5, 3, tcell.ButtonNone, tcell.ModNone))
	assert.Assert(t, e != nil)
	assert.Equal(t, s.openMenuName, "")

	// A double click (a quick second click) opens the menu, like a click.
	capture(tview.MouseLeftDoubleClick, at(13)) // " View "
	assert.Equal(t, s.openMenuName, "View")
}

func TestMenuWidthCountsColumns(t *testing.T) {
	// "•" is 3 bytes but 1 column.
	assert.Equal(t, menuWidth([]action{{name: "• Instances"}, {name: "  Refresh"}}), 11)
}

func TestOpenTemplateErrorKeepsForm(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.showOpenTemplate()
	field, ok := s.app.GetFocus().(*tview.InputField)
	assert.Assert(t, ok)
	field.SetText("~nobody/a.yaml") // "~user" paths cannot be expanded
	sendKey(s, tcell.KeyEnter)      // to the Open button
	sendKey(s, tcell.KeyEnter)      // the error is shown
	dialogButton, isButton := s.app.GetFocus().(*tview.Button)
	assert.Assert(t, isButton && dialogButton.GetLabel() == "OK", "the error is shown")
	sendKey(s, tcell.KeyEnter)

	// The form is shown again with the text, on the Open button.
	button, ok := s.app.GetFocus().(*tview.Button)
	assert.Assert(t, ok)
	assert.Equal(t, button.GetLabel(), "Open")
	assert.Equal(t, field.GetText(), "~nobody/a.yaml")
}

func TestLoadIsInBackground(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	var pending []func()
	s.runAsync = func(work, done func()) {
		work()
		pending = append(pending, done)
	}

	// While the view is loaded, it shows "Loading..." and has no selected row.
	switchTo(t, s, 1)
	assert.DeepEqual(t, listTexts(s), []string{"Loading..."})
	assert.Equal(t, s.currentRow(), -1)
	assert.Assert(t, pressRune(s, 'x') == nil)
	assert.DeepEqual(t, b.keyRows, []int{-1})

	// Switching again before the load is done ignores the result of the first load.
	switchTo(t, s, 2)
	assert.Equal(t, len(pending), 2)
	pending[0]()
	assert.DeepEqual(t, listTexts(s), []string{"Loading..."})
	pending[1]()
	assert.DeepEqual(t, listTexts(s), []string{"No C"})

	// A refresh keeps showing the rows until the new rows are loaded.
	switchTo(t, s, 0)
	pending[2]()
	a.next = []string{"a0", "a1", "a2", "a3"}
	pressKey(s, tcell.KeyF5)
	assert.DeepEqual(t, listTexts(s), []string{"a1", "a2", "a3"})

	// The row selected while the refresh runs stays selected.
	s.list.SetCurrentItem(2)
	pending[3]()
	assert.DeepEqual(t, listTexts(s), []string{"a0", "a1", "a2", "a3"})
	assert.Equal(t, s.currentKey(), "a3")
}

func TestNewerLoadCancelsOlder(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.runAsync = func(work, _ func()) { work() }
	pressKey(s, tcell.KeyF5)
	pressKey(s, tcell.KeyF5)
	assert.Equal(t, len(a.ctxs), 3)
	assert.ErrorIs(t, a.ctxs[1].Err(), context.Canceled)
	assert.NilError(t, a.ctxs[2].Err())
}

func TestAltKeySwitchesOpenMenu(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.openMenu(0)
	assert.Equal(t, s.openMenuName, "File")
	assert.Assert(t, s.handleGlobalKey(tcell.NewEventKey(tcell.KeyRune, 'v', tcell.ModAlt)) == nil)
	assert.Equal(t, s.openMenuName, "View")
}

func TestInputFormExactKeepsSpaces(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	var got []string
	s.showInputForm(" T ", "OK", []inputField{{label: "Name"}, {label: "File", exact: true}}, func(values []string) error {
		got = values
		return nil
	})
	form := s.app.GetFocus().(*tview.InputField)
	form.SetText(" n ")
	sendKey(s, tcell.KeyTab)
	s.app.GetFocus().(*tview.InputField).SetText(" f ")
	sendKey(s, tcell.KeyTab)
	sendKey(s, tcell.KeyEnter)
	assert.DeepEqual(t, got, []string{"n", " f "})
}

func TestSwitchViewReloadsView(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	assert.Equal(t, a.loads, 1)
	assert.Equal(t, b.loads, 0)

	switchTo(t, s, 1)
	assert.Equal(t, b.loads, 1)
	switchTo(t, s, 0)
	assert.Equal(t, a.loads, 2)

	// Switching to the current view does nothing
	switchTo(t, s, 0)
	assert.Equal(t, a.loads, 2)
}

func TestSwitchViewKeepsSelection(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.list.SetCurrentItem(2)

	switchTo(t, s, 1)
	assert.Equal(t, s.list.GetCurrentItem(), 0)
	s.list.SetCurrentItem(1)

	switchTo(t, s, 0)
	assert.Equal(t, s.list.GetCurrentItem(), 2)
	assert.Equal(t, s.currentKey(), "a3")

	switchTo(t, s, 1)
	assert.Equal(t, s.currentKey(), "b2")
}

func TestRefreshKeepsSelectionByKey(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.list.SetCurrentItem(1)

	// A row is added before the selected one
	a.next = []string{"a0", "a1", "a2", "a3"}
	pressKey(s, tcell.KeyF5)
	assert.Equal(t, a.loads, 2)
	assert.Equal(t, s.currentKey(), "a2")
}

func TestKeysGoToCurrentView(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.list.SetCurrentItem(1)
	assert.Assert(t, pressRune(s, 'x') == nil)

	switchTo(t, s, 1)
	assert.Assert(t, pressRune(s, 'x') == nil)

	switchTo(t, s, 2)
	assert.Assert(t, pressRune(s, 'x') == nil)

	assert.DeepEqual(t, a.keys, []rune{'x'})
	assert.DeepEqual(t, a.keyRows, []int{1})
	assert.DeepEqual(t, b.keys, []rune{'x'})
	assert.DeepEqual(t, b.keyRows, []int{0})
	// The view without rows gets -1 as the selected row
	assert.DeepEqual(t, c.keyRows, []int{-1})
}

func TestShortcutsAreIgnoredOutsideList(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.app.SetFocus(tview.NewInputField())

	assert.Assert(t, pressKey(s, tcell.KeyF9) != nil)
	assert.Assert(t, s.handleGlobalKey(tcell.NewEventKey(tcell.KeyRune, 'v', tcell.ModAlt)) != nil)
	assert.Equal(t, s.openMenuName, "")
	assert.Equal(t, len(a.keys), 0)
}

func TestLoadErrorIsShownInView(t *testing.T) {
	a, b, c := threeViews()
	b.loadErr = errors.New("boom [x]")
	s := newTestState(t, a, b, c)

	switchTo(t, s, 1)
	texts := listTexts(s)
	assert.Equal(t, len(texts), 1)
	assert.Assert(t, strings.Contains(texts[0], "boom"), texts[0])
	assert.Equal(t, s.currentRow(), -1)

	// Switching to a view that loads fine shows its rows again.
	switchTo(t, s, 0)
	assert.DeepEqual(t, listTexts(s), []string{"a1", "a2", "a3"})
}

func TestEmptyViewHasNoSelectedRow(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	switchTo(t, s, 2)
	assert.Equal(t, s.currentRow(), -1)
	assert.Equal(t, s.currentKey(), "")
}

func TestFmtFooter(t *testing.T) {
	a, _, _ := threeViews()
	footer := fmtFooter(a)
	assert.Assert(t, strings.Contains(footer, "A-footer"), footer)
	assert.Assert(t, strings.Contains(footer, "F9[::-] Menu"), footer)
	assert.Assert(t, !strings.Contains(footer, "B-footer"), footer)
	assert.Assert(t, !strings.Contains(footer, "Tab"), footer)
}

func TestPlaceholderViews(t *testing.T) {
	for _, v := range []view{&placeholderView{name: "Placeholder", message: "It is coming soon."}} {
		_, err := v.load(t.Context())
		assert.NilError(t, err)
		assert.Equal(t, len(v.rows()), 0)
		assert.Assert(t, strings.Contains(v.emptyText(), "coming soon"), v.emptyText())
		e := tcell.NewEventKey(tcell.KeyRune, 'd', tcell.ModNone)
		assert.Equal(t, v.handleKey(e, -1), e, "placeholder views must not handle keys")
	}
}

// sendKey sends the key to the focused widget, like the application does.
func sendKey(s *State, k tcell.Key) {
	s.app.GetFocus().InputHandler()(tcell.NewEventKey(k, 0, tcell.ModNone), func(p tview.Primitive) { s.app.SetFocus(p) })
}

func TestSwitchAwayWhileLoadingKeepsSelection(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	s.list.SetCurrentItem(2)
	switchTo(t, s, 1)
	var pending []func()
	s.runAsync = func(work, done func()) {
		work()
		pending = append(pending, done)
	}
	// Leave view A again while it still shows "Loading...".
	switchTo(t, s, 0)
	switchTo(t, s, 1)
	pending[1]()
	switchTo(t, s, 0)
	pending[2]()
	assert.Equal(t, s.currentKey(), "a3")
}

func TestRunCreateShowsInstances(t *testing.T) {
	a, b, c := threeViews()
	s := newTestState(t, a, b, c)
	switchTo(t, s, 1)
	// The app is not running, so it cannot be suspended; the view is switched anyway.
	s.runCreate("a2", func() error { return nil })
	assert.Equal(t, s.cur, 0)
}

func TestInstancesViewFileMenu(t *testing.T) {
	s := &State{ctx: t.Context(), app: tview.NewApplication()}
	var names []string
	for _, a := range newInstancesView(s).fileActions() {
		names = append(names, a.name)
	}
	assert.DeepEqual(t, names, []string{"New instance...", "Open a template file..."})
}
