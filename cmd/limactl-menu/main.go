// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/lima-vm/lima/v2/pkg/gendoc"
	"github.com/lima-vm/lima/v2/pkg/limactlutil"
	"github.com/lima-vm/lima/v2/pkg/version"
)

var (
	cPrim = tcell.NewRGBColor(0x32, 0xCD, 0x32)
	cSec  = tcell.NewRGBColor(0x4E, 0x9A, 0x06)
	cBord = tcell.NewRGBColor(0x55, 0x55, 0x55)
	cTxt  = tcell.ColorDefault
	cDim  = tcell.ColorDarkCyan

	// sActive is the style of the activated buttons and the selected dropdown options.
	sActive = tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(cPrim)
	// sField is the style of the form fields, readable on both dark and light terminal themes.
	sField = tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(tcell.ColorLightGray)
)

type State struct {
	limactl string
	ctx     context.Context
	app     *tview.Application
	list    *tview.List
	header  *tview.TextView
	panel   *tview.Flex
	footer  *tview.TextView
	flex    *tview.Flex
	menuBar *tview.TextView
	// menus are the menus of the menu bar.
	menus []menu
	// openMenuName is the name of the open menu of the menu bar, or "" when no menu is open.
	openMenuName string
	// status is the status line shown above the footer until a key is pressed.
	status *tview.TextView
	// createView is the root of the create form, restored after an error message.
	createView *tview.Flex

	// views are the views of the menu, in the order of the View menu.
	views []view
	// cur is the index of the current view in views.
	cur int
	// selected is the key of the selected row of each view, restored when switching back to the view.
	selected []string
	// rowCount is the number of rows of the current view shown in the list.
	rowCount int
	// loadErr is the error of the last load of the current view.
	loadErr error
	// loading is true while the current view is loaded for the first time after switching to it.
	loading bool
	// loadSeq is incremented on each load, so that the result of an older load is ignored.
	loadSeq int
	// cancelCmd cancels the command running in the background, or is nil.
	// The other keys are ignored while it runs.
	cancelCmd context.CancelFunc
	// quitAfterCmd is set by F10 while a command runs, to quit once it has stopped.
	quitAfterCmd bool
	// cancelLoad cancels the running load, when a newer load supersedes it.
	cancelLoad context.CancelFunc
	// runAsync runs work in the background, and then done on the UI thread.
	// It is replaced in the tests to run both at once.
	runAsync func(work, done func())
	// listWidth is the available inner width for list columns, or 0 when unbounded.
	listWidth int
}

func main() {
	if err := newApp().Execute(); err != nil {
		logrus.Fatal(err)
	}
}

func newApp() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "limactl-menu",
		Short:         "TUI menu for Lima instances (EXPERIMENTAL)",
		Version:       strings.TrimPrefix(version.Version, "v"),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          runMenu,
		// The hidden generate-doc command must not add a completion command.
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		Annotations: map[string]string{
			// Show "limactl menu" rather than "limactl-menu" in the usage and in the docs
			cobra.CommandDisplayNameAnnotation: "limactl menu",
		},
	}
	cmd.AddCommand(newGenDocCommand())
	return cmd
}

func newGenDocCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "generate-doc DIR",
		Short:  "Generate documentation pages",
		Args:   cobra.ExactArgs(1),
		RunE:   genDocAction,
		Hidden: true,
	}
	cmd.Flags().String("content-mode", gendoc.ContentModeCLI, "Content to generate (cli: the cli-reference pages for docsy)")
	return cmd
}

func genDocAction(cmd *cobra.Command, args []string) error {
	contentMode, err := cmd.Flags().GetString("content-mode")
	if err != nil {
		return err
	}
	if contentMode != gendoc.ContentModeCLI {
		return fmt.Errorf("unknown content mode %q", contentMode)
	}
	return gendoc.Docsy(cmd.Root(), args[0])
}

func runMenu(cmd *cobra.Command, _ []string) error {
	limactl, err := limactlutil.Path()
	if err != nil {
		return err
	}
	s := &State{limactl: limactl, ctx: cmd.Context()}
	s.setViews(newInstancesView(s), newDisksView(s), newNetworksView(s))
	return s.run()
}

// setViews sets the views of the menu, in the order of the View menu.
func (s *State) setViews(views ...view) {
	s.views = views
	s.selected = make([]string, len(views))
	s.cur = 0
}

func (s *State) run() error {
	s.app = tview.NewApplication().EnableMouse(true)
	s.setupStyles()
	s.buildUI()
	s.loading = true
	s.populateList()
	s.loadView("")
	s.app.SetRoot(s.flex, true).SetFocus(s.list)
	return s.app.Run()
}

// goAsync is the default runAsync: it runs work in a goroutine, so that a slow limactl
// does not freeze the menu.
func (s *State) goAsync(work, done func()) {
	go func() {
		work()
		s.app.QueueUpdateDraw(done)
	}()
}

func (s *State) setupStyles() {
	tview.Styles.PrimitiveBackgroundColor = tcell.ColorDefault
	tview.Styles.ContrastBackgroundColor = tcell.ColorDefault
	tview.Styles.PrimaryTextColor = cTxt
	tview.Styles.SecondaryTextColor = cDim
	tview.Styles.TertiaryTextColor = cDim
	tview.Styles.InverseTextColor = tcell.ColorBlack
	tview.Styles.ContrastSecondaryTextColor = cTxt
}

// buildUI builds the widgets of the main screen. s.app must be set.
func (s *State) buildUI() {
	s.list = tview.NewList().
		SetHighlightFullLine(true).
		SetMainTextColor(cTxt).
		SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	s.list.SetInputCapture(s.handleListInput)

	s.header = tview.NewTextView().SetWrap(false).SetTextColor(cDim)

	s.panel = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(s.header, 1, 0, false).
		AddItem(s.list, 0, 1, true)
	s.panel.SetBorder(true).
		SetBorderColor(cBord).
		SetTitleAlign(tview.AlignLeft).
		SetTitleColor(cPrim).
		SetBorderPadding(1, 1, 1, 1)

	s.footer = tview.NewTextView().SetDynamicColors(true)

	s.status = tview.NewTextView().
		SetDynamicColors(true).
		SetText(" Press [::b]F9[::-] to open the menu bar, or [::b]F1[::-] to show the usage")

	if s.runAsync == nil {
		s.runAsync = s.goAsync
	}
	s.menus = s.newMenus()
	s.menuBar = s.newMenuBar()

	s.flex = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(s.menuBar, 1, 0, false).
		AddItem(s.panel, 0, 1, true).
		AddItem(s.status, 1, 1, false).
		AddItem(s.footer, 1, 1, false)

	s.app.SetInputCapture(s.handleGlobalKey)
	s.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		sw, _ := screen.Size()
		if w := max(1, sw-4); w != s.listWidth {
			s.listWidth = w
			s.refreshHeaderAndRows()
		}
		return false
	})
}

func (s *State) currentView() view {
	return s.views[s.cur]
}

// loadView loads the current view in the background, and then shows its rows
// and selects the row with the given key. An empty key keeps the row that is
// selected when the rows arrive.
func (s *State) loadView(key string) {
	v := s.currentView()
	if s.cancelLoad != nil {
		s.cancelLoad()
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.cancelLoad = cancel
	s.loadSeq++
	seq := s.loadSeq
	var apply func()
	var err error
	s.runAsync(func() {
		apply, err = v.load(ctx)
	}, func() {
		if seq != s.loadSeq {
			// A newer load (e.g., after switching the view) has started.
			return
		}
		cancel()
		if key == "" {
			key = s.currentKey()
		}
		if apply != nil {
			apply()
		}
		s.loadErr = err
		s.loading = false
		s.populateList()
		s.selectKey(key)
	})
}

func viewHeader(v view, width int) string {
	if wv, ok := v.(widthAwareView); ok {
		return wv.headerForWidth(width)
	}
	return v.header()
}

func viewRows(v view, width int) []string {
	if wv, ok := v.(widthAwareView); ok {
		return wv.rowsForWidth(width)
	}
	return v.rows()
}

func (s *State) refreshHeaderAndRows() {
	v := s.currentView()
	s.header.SetText(viewHeader(v, s.listWidth))
	if s.loading || s.loadErr != nil || s.rowCount == 0 {
		return
	}
	rows := viewRows(v, s.listWidth)
	for i, row := range rows {
		if i < s.list.GetItemCount() {
			s.list.SetItemText(i, row, "")
		}
	}
}

func (s *State) populateList() {
	v := s.currentView()
	s.panel.SetTitle(" " + v.title() + " ")
	s.header.SetText(viewHeader(v, s.listWidth))
	s.footer.SetText(fmtFooter(v))
	s.list.Clear()
	s.rowCount = 0
	switch rows := viewRows(v, s.listWidth); {
	case s.loading:
		s.list.AddItem("Loading...", "", 0, nil)
	case s.loadErr != nil:
		s.list.AddItem("[red]"+tview.Escape("Error: "+s.loadErr.Error())+"[-]", "", 0, nil)
	case len(rows) == 0:
		s.list.AddItem(v.emptyText(), "", 0, nil)
	default:
		s.rowCount = len(rows)
		for i, row := range rows {
			s.list.AddItem(row, "", 0, func() {
				v.selectRow(i)
			})
		}
	}
	s.list.SetCurrentItem(0)
}

// fmtFooter returns the footer: the keys of the view between the keys common to all the views.
func fmtFooter(v view) string {
	footer := " [::r]F1[::-] Help  "
	if vf := v.footer(); vf != "" {
		footer += vf + "  "
	}
	return footer + "[::r]F5[::-] Refresh  [::r]F9[::-] Menu  [::r]F10[::-] Quit"
}

// currentRow returns the index of the selected row of the current view, or -1 if no row is selected.
func (s *State) currentRow() int {
	idx := s.list.GetCurrentItem()
	if idx >= 0 && idx < s.rowCount {
		return idx
	}
	return -1
}

// currentKey returns the key of the selected row of the current view, or "" if no row is selected.
func (s *State) currentKey() string {
	if row := s.currentRow(); row >= 0 {
		return s.currentView().rowKey(row)
	}
	return ""
}

// selectKey selects the row with the given key in the current view.
// The selection is not changed if there is no such row.
func (s *State) selectKey(key string) {
	if key == "" {
		return
	}
	v := s.currentView()
	for i := range s.rowCount {
		if v.rowKey(i) == key {
			s.list.SetCurrentItem(i)
			return
		}
	}
}

// switchView switches to the i-th view, restoring the row that was selected when leaving it.
func (s *State) switchView(i int) {
	if i < 0 || i >= len(s.views) || i == s.cur {
		return
	}
	// While the view is loading, no row is selected, and the remembered row is kept.
	if key := s.currentKey(); key != "" {
		s.selected[s.cur] = key
	}
	s.cur = i
	s.loading = true
	s.loadErr = nil
	s.populateList()
	s.loadView(s.selected[i])
}

func (s *State) handleListInput(e *tcell.EventKey) *tcell.EventKey {
	if e.Key() != tcell.KeyRune {
		return e
	}

	switch e.Rune() {
	case 'j':
		return tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone)
	case 'k':
		return tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModNone)
	case 'q', 'Q':
		s.app.Stop()
		return nil
	default:
		return e
	}
}

// showStatus shows the text in the status line above the footer, until a key is pressed.
func (s *State) showStatus(text string) {
	if s.status == nil {
		s.status = tview.NewTextView().SetDynamicColors(true)
		s.flex.RemoveItem(s.footer)
		s.flex.AddItem(s.status, 1, 1, false).AddItem(s.footer, 1, 1, false)
	}
	s.status.SetText(text)
}

func (s *State) handleGlobalKey(e *tcell.EventKey) *tcell.EventKey {
	if s.cancelCmd != nil {
		switch e.Key() {
		case tcell.KeyCtrlC:
			s.cancelCmd()
		case tcell.KeyF10:
			s.quitAfterCmd = true
			s.cancelCmd()
		}
		return nil
	}
	if s.status != nil {
		s.flex.RemoveItem(s.status)
		s.status = nil
	}

	switch e.Key() {
	case tcell.KeyCtrlC, tcell.KeyF10:
		s.app.Stop()
		return nil
	case tcell.KeyCtrlN:
		return tcell.NewEventKey(tcell.KeyDown, 0, tcell.ModNone)
	case tcell.KeyCtrlP:
		return tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModNone)
	case tcell.KeyF9:
		if s.openMenuName != "" {
			s.closeMenu()
			return nil
		}
	}

	// A menu can be opened while another menu is open.
	if i := menuKey(s.menus, e); i >= 0 && s.openMenuName != "" {
		s.openMenu(i)
		return nil
	}

	// The shortcuts below are only for the list; other screens
	// (e.g., the input fields of the create form) receive the keys as is.
	if s.app.GetFocus() != s.list {
		return e
	}

	if i := menuKey(s.menus, e); i >= 0 {
		s.openMenu(i)
		return nil
	}

	switch {
	case e.Key() == tcell.KeyF9:
		s.openMenu(0)
		return nil
	case e.Key() == tcell.KeyF1, e.Rune() == 'h', e.Rune() == '?':
		s.showHelp()
		return nil
	case e.Key() == tcell.KeyF5:
		s.refreshList()
		return nil
	}

	return s.currentView().handleKey(e, s.currentRow())
}

func (s *State) showHelp() {
	help := `[green]Keybindings:[-]

  [green]F1[-] / [green]?[-] / [green]h[-]   Help (this screen)
  [green]F5[-]           Refresh the list
  [green]F9[-]           Open the menu bar (Left / Right: switch menus, Esc: close)
  [green]Alt[-]+letter   Open a menu, e.g., Alt+V for View
  [green]F10[-] / [green]q[-]      Quit`
	if vh := s.currentView().help(); vh != "" {
		help += fmt.Sprintf("\n\n[green]%s:[-]\n\n%s", s.currentView().title(), vh)
	}
	tv := tview.NewTextView().
		SetDynamicColors(true).
		SetText(help)
	buttons := newFormStyled().
		AddButton("Show limactl --help", s.showUsage).
		AddButton("Cancel", s.backToList).
		SetCancelFunc(s.backToList)
	buttons.SetBorderPadding(0, 0, 0, 0)
	buttons.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		return formArrowKey(buttons, e)
	})
	helpView := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(tv, 0, 1, false).
		AddItem(buttons, 1, 0, true)
	helpView.SetBorder(true).
		SetBorderColor(cBord).
		SetTitle(" Help ").
		SetTitleAlign(tview.AlignLeft).
		SetTitleColor(cPrim).
		SetBorderPadding(1, 1, 1, 1)
	s.app.SetRoot(helpView, true).SetFocus(buttons)
}

func (s *State) showUsage() {
	out, err := exec.CommandContext(s.ctx, s.limactl, "--help").CombinedOutput()
	if err != nil {
		s.showTextView(" Error ", "Failed to get the usage: "+tview.Escape(err.Error()))
		return
	}
	s.showTextView(" limactl --help ", tview.Escape(string(out)))
}

// refreshList reloads the current view, keeping the selected row.
func (s *State) refreshList() {
	s.loadView("")
}

// action is an item of the actions menu.
type action struct {
	name string
	fn   func()
}

// showActions shows the actions menu with the given actions and a "Cancel" item.
func (s *State) showActions(title string, actions []action) {
	modal := tview.NewList().
		SetSelectedStyle(tcell.StyleDefault.Reverse(true)).
		SetHighlightFullLine(true).
		SetMainTextColor(cTxt)
	modal.SetBorder(true).
		SetBorderColor(cBord).
		SetTitle(title).
		SetTitleAlign(tview.AlignLeft).
		SetTitleColor(cSec).
		SetBorderPadding(1, 1, 1, 1)
	modal.SetInputCapture(s.handleListInput)

	for _, a := range append(actions, action{"Cancel", nil}) {
		modal.AddItem("  "+a.name, "", 0, func() {
			s.backToList()
			if a.fn != nil {
				a.fn()
			}
		})
	}
	modal.SetDoneFunc(s.backToList)

	s.app.SetRoot(modal, true).SetFocus(modal)
}

func (s *State) showTextView(title, text string) {
	tv := tview.NewTextView().
		SetDynamicColors(true).
		SetWrap(true).
		SetWordWrap(true).
		SetScrollable(true).
		SetText(text)
	tv.SetBorder(true).
		SetBorderColor(cBord).
		SetTitle(title).
		SetTitleAlign(tview.AlignLeft).
		SetTitleColor(cPrim).
		SetBorderPadding(1, 1, 1, 1)

	s.app.SetRoot(tv, true)

	tv.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyEscape || e.Rune() == 'q' || e.Rune() == 'Q' {
			s.backToList()
			return nil
		}
		return e
	})
}

func (s *State) confirm(text string, onYes func()) {
	m := tview.NewModal().
		SetText(text).
		AddButtons([]string{"Yes", "No"}).
		SetDoneFunc(func(i int, _ string) {
			s.backToList()
			if i == 0 {
				onYes()
			}
		})
	styleModal(m)
	s.app.SetRoot(m, false).SetFocus(m)
}

// styleModal sets the border and button styles of the modal.
func styleModal(m *tview.Modal) {
	m.SetBorderColor(cBord)

	m.SetButtonStyle(
		tcell.StyleDefault.
			Foreground(tcell.ColorDefault).
			Background(tcell.ColorDefault),
	)

	m.SetButtonActivatedStyle(sActive)
}

// execCmd runs `limactl ACTION NAME`, and then selects the row with the given name.
func (s *State) execCmd(action, name string) {
	s.runSuspended(name, func() error {
		return s.runLimactl(nil, action, name)
	})
}

// runCreate is like runSuspended for creating the instance with the given name.
// It switches to the Instances view (the first view) first, so that the new
// instance is shown and selected.
func (s *State) runCreate(name string, fn func() error) {
	s.switchView(0)
	s.runSuspended(name, fn)
}

// runSuspended suspends the menu while running fn, and then refreshes the current view
// and selects the row with the given key.
func (s *State) runSuspended(key string, fn func() error) {
	suspend := s.app.Suspend(func() {
		if err := fn(); err != nil {
			fmt.Fprintf(os.Stderr, "%v\nPress Enter to go back to the menu.\n", err)
			if _, err = bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
				fmt.Fprintf(os.Stderr, "couldn't read enter input: %v\n", err)
				return
			}
		}

		s.loadView(key)
	})

	if !suspend {
		s.showTextView(" ERROR ", "Unable to suspend the menu")
		return
	}
}

// runCaptured runs `limactl SUB ARGS...` (e.g., `limactl disk ARGS...`) in the
// background, while showing a message, and then selects the row with the given key.
//
// The output is captured rather than shown on the terminal, because limactl
// reports some failures (e.g., a disk that cannot be unlocked or deleted) only as
// warnings, and they would be hidden when the menu comes back. The output is shown
// when the command fails or warns.
func (s *State) runCaptured(key, sub string, args ...string) {
	cmdline := tview.Escape("limactl " + sub + " " + strings.Join(args, " "))
	m := tview.NewModal().SetText("Running `" + cmdline + "` ...\n\nPress Ctrl+C to cancel.")
	styleModal(m)
	s.app.SetRoot(m, false)
	// Ctrl+C cancels the command, and F10 also quits once it has stopped.
	ctx, cancel := context.WithCancel(s.ctx)
	s.cancelCmd = cancel

	var out []byte
	var err error
	s.runAsync(func() {
		out, err = exec.CommandContext(ctx, s.limactl, append([]string{sub}, args...)...).CombinedOutput()
	}, func() {
		cancelled := ctx.Err() != nil
		cancel()
		s.cancelCmd = nil
		if s.quitAfterCmd {
			s.app.Stop()
			return
		}
		s.backToList()
		s.loadView(key)
		problem := cmdProblem(out, err)
		if cancelled {
			problem = strings.TrimSpace("The command was cancelled.\n\n" + problem)
		}
		if problem != "" {
			s.showTextView(" "+cmdline+" ", tview.Escape(problem))
		}
	})
}

// logTimeRegexp matches the timestamp at the start of a log line of limactl.
var logTimeRegexp = regexp.MustCompile(`(?m)^time="[^"]*" `)

// cmdProblem returns the output of a limactl command to show to the user,
// or "" when the command succeeded without warnings.
func cmdProblem(out []byte, err error) string {
	// Drop the timestamps of the log lines, to make them easier to read.
	text := strings.TrimSpace(logTimeRegexp.ReplaceAllString(string(out), ""))
	if err != nil {
		if text == "" {
			return err.Error()
		}
		return text + "\n\n" + err.Error()
	}
	for _, level := range []string{"level=warning", "level=error", "level=fatal"} {
		if strings.Contains(text, level) {
			return text
		}
	}
	return ""
}

// fmtListWarning formats the warnings of `limactl SUB ls` (e.g., `limactl disk ls`)
// for the status line: the first line, and the number of the other lines.
func fmtListWarning(sub, warning string) string {
	lines := strings.Split(warning, "\n")
	text := " [yellow]limactl " + sub + " ls: " + tview.Escape(lines[0])
	if len(lines) > 1 {
		text += fmt.Sprintf(" (and %d more)", len(lines)-1)
	}
	return text + "[-]"
}

// runLimactl runs limactl on the terminal. When stdin is nil, os.Stdin is used.
func (s *State) runLimactl(stdin io.Reader, args ...string) error {
	cmd := exec.CommandContext(context.Background(), s.limactl, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if stdin != nil {
		cmd.Stdin = stdin
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("limactl %s failed: %w", strings.Join(args, " "), err)
	}
	return nil
}
