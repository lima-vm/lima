// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"

	"github.com/gdamore/tcell/v2"
)

// view is one screen of the menu, such as Instances, Disks, or Networks
// To add a view, implement it in a new file and add it to State.views in runMenu
// A row argument is -1 when no row is selected.
type view interface {
	title() string
	// load fetches the rows, typically by running `limactl ... --json`.
	// It runs in the background, so it must not change the view: the returned
	// function is called on the UI thread to store the fetched rows.
	// It must not write to the terminal; the returned error is shown in the view.
	load(ctx context.Context) (func(), error)
	header() string
	rows() []string
	// rowKey identifies a row (e.g., by name) to keep it selected across refreshes
	rowKey(i int) string
	emptyText() string
	// selectRow is called when Enter is pressed on a row
	selectRow(i int)
	// fileActions returns the items of the File menu above Exit, such as New
	fileActions() []action
	// actions returns the items of the Edit menu
	actions(row int) []action
	// handleKey returns nil if it handled the key
	handleKey(e *tcell.EventKey, row int) *tcell.EventKey
	footer() string
	help() string
}

type widthAwareView interface {
	headerForWidth(width int) string
	rowsForWidth(width int) []string
}
