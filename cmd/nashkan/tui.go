package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

type rulesUI struct {
	app     *tview.Application
	store   domainrules.Store
	layout  *tview.Flex
	list    *tview.List
	input   *tview.InputField
	status  *tview.TextView
	reload  *tview.TextView
	entries []domainrules.Entry
	removal string
}

func runTUI(store domainrules.Store, notice string) error {
	app := tview.NewApplication().EnablePaste(true)
	configureRulesUI(app, store, notice)
	return app.Run()
}

func configureRulesUI(app *tview.Application, store domainrules.Store, notice string) {
	ui := &rulesUI{
		app:    app,
		store:  store,
		layout: tview.NewFlex().SetDirection(tview.FlexRow),
		list:   tview.NewList().ShowSecondaryText(false),
		input:  tview.NewInputField().SetLabel("Domain (Enter/Esc) "),
		status: tview.NewTextView(),
		reload: tview.NewTextView(),
	}
	ui.list.SetBorder(true).SetTitle(" Saved domains ")
	ui.list.SetInputCapture(ui.handleListKey)
	ui.list.SetChangedFunc(func(_ int, _, host string, _ rune) {
		ui.status.SetText("Selected " + host)
	})
	ui.input.SetDoneFunc(ui.finishAdd)
	keys := tview.NewTextView().SetText("↑/↓ Select  ←/→ Pan  a Add  r Remove\ne Enable  d Disable  f Refresh  q Quit")
	ui.layout.AddItem(ui.list, 0, 1, true).
		AddItem(keys, 2, 0, false).
		AddItem(ui.input, 0, 0, false).
		AddItem(ui.status, 3, 0, false).
		AddItem(ui.reload, 0, 0, false)
	if err := ui.refresh(""); err != nil {
		ui.status.SetText(err.Error())
	} else if len(ui.entries) == 0 {
		ui.status.SetText("No domains saved. Press a to add one.")
	}
	if notice != "" {
		fmt.Fprint(ui.status, "\n"+notice)
	}
	app.SetRoot(ui.layout, true).SetFocus(ui.list)
}

func (ui *rulesUI) refresh(preferredHost string) error {
	previous := ui.list.GetCurrentItem()
	if preferredHost == "" && previous >= 0 && previous < len(ui.entries) {
		preferredHost = ui.entries[previous].Host
	}
	entries, err := ui.store.List()
	if err != nil {
		return err
	}
	ui.entries = entries
	ui.list.Clear()
	selected := min(max(previous, 0), len(entries)-1)
	for index, entry := range entries {
		ui.list.AddItem(fmt.Sprintf("%-8s  %s", stateLabel(entry.Enabled), entry.Host), entry.Host, 0, nil)
		if entry.Host == preferredHost {
			selected = index
		}
	}
	if len(entries) > 0 {
		ui.list.SetCurrentItem(selected)
	}
	return nil
}

func (ui *rulesUI) handleListKey(event *tcell.EventKey) *tcell.EventKey {
	if ui.removal != "" {
		return ui.handleRemovalKey(event)
	}
	if event.Key() != tcell.KeyRune {
		return event
	}
	switch event.Rune() {
	case 'q':
		ui.app.Stop()
	case 'a':
		ui.status.SetText("")
		ui.input.SetText("")
		ui.layout.ResizeItem(ui.input, 1, 0)
		ui.app.SetFocus(ui.input)
	case 'f':
		if err := ui.refresh(""); err != nil {
			ui.status.SetText(err.Error())
		} else {
			ui.status.SetText("Refreshed saved domains.")
		}
	case 'e', 'd', 'r':
		index := ui.list.GetCurrentItem()
		if index < 0 || index >= len(ui.entries) {
			ui.status.SetText("No domain selected. Press a to add one.")
			return nil
		}
		host := ui.entries[index].Host
		switch event.Rune() {
		case 'e':
			ui.update(domainrules.Enable, host)
		case 'd':
			ui.update(domainrules.Disable, host)
		case 'r':
			ui.removal = host
			ui.status.SetText("y Remove  Esc Cancel\n" + host)
		}
	default:
		return event
	}
	return nil
}

func (ui *rulesUI) finishAdd(key tcell.Key) {
	switch key {
	case tcell.KeyEscape:
		ui.status.SetText("Add canceled.")
	case tcell.KeyEnter:
		if !ui.update(domainrules.Add, ui.input.GetText()) {
			return
		}
	default:
		return
	}
	ui.layout.ResizeItem(ui.input, 0, 0)
	ui.app.SetFocus(ui.list)
}

func (ui *rulesUI) handleRemovalKey(event *tcell.EventKey) *tcell.EventKey {
	switch event.Key() {
	case tcell.KeyLeft, tcell.KeyRight:
		return event
	case tcell.KeyEscape, tcell.KeyEnter:
		ui.removal = ""
		ui.status.SetText("Removal canceled.")
	case tcell.KeyRune:
		if event.Rune() == 'y' {
			host := ui.removal
			ui.removal = ""
			ui.update(domainrules.Remove, host)
		}
	}
	return nil
}

// update reports whether the operation succeeded, so the add prompt can stay
// open for correction after an error.
func (ui *rulesUI) update(operation domainrules.Operation, input string) bool {
	res, err := ui.store.Update(operation, input)
	if err != nil {
		ui.status.SetText(err.Error())
		return false
	}
	message := fmt.Sprintf("%s is already %s.", res.Host, stateLabel(operation == domainrules.Enable))
	if res.Changed {
		message = updateMessage(operation, res.Host)
		ui.reload.SetText(syncProxyTUIMessage(ui.store.Path, operation, res.Digest))
		ui.layout.ResizeItem(ui.reload, 2, 0)
	}
	if err := ui.refresh(res.Host); err != nil {
		message += " Refresh failed. Press f to retry. " + err.Error()
	}
	ui.status.SetText(message)
	return true
}

func syncProxyTUIMessage(rulesPath string, operation domainrules.Operation, digest string) string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := proxy.RequestReload(ctx, rulesPath)
	if errors.Is(err, proxy.ErrProxyNotRunning) {
		return "No proxy running. Run nashkan setup; new window in Safari on enable."
	}
	if st.LastError != "" {
		return "Proxy kept previous rules: " + st.LastError
	}
	if err != nil {
		return "Could not confirm with proxy: " + err.Error()
	}
	if st.RulesDigest != digest {
		return "Proxy loaded newer rules from another change. Press f to refresh."
	}
	if operation == domainrules.Disable || operation == domainrules.Remove {
		return "Proxy loaded rules. New tab if cached."
	}
	switch st.State {
	case proxy.StateApplied:
		return "Applied to macOS. Safari: open a new window."
	case proxy.StateSetup:
		return "Setup needed. Run nashkan setup."
	case proxy.StateSaved:
		return "Saved, not applied: " + st.StateReason
	}
	return "Loaded. cmux: new tab; Safari: new window; PAC: new URL."
}
