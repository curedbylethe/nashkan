package main

import (
	"bytes"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

func TestTUIAndCLIUseTheSameSavedRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	store := domainrules.Store{Path: path}
	cli := func(args ...string) string {
		t.Helper()
		var out, info bytes.Buffer
		if code := run(append([]string{"-rules", path}, args...), &out, &info); code != 0 {
			t.Fatalf("CLI %v exited %d: %s", args, code, &info)
		}
		return out.String()
	}

	start := func(width, height int) (func(tcell.Key, rune), func(string), func()) {
		t.Helper()
		screen := tcell.NewSimulationScreen("")
		app := tview.NewApplication().SetScreen(screen)
		screen.SetSize(width, height)
		configureRulesUI(app, store, "startup notice")
		drawn := make(chan string, 64)
		app.SetAfterDrawFunc(func(screen tcell.Screen) {
			var frame strings.Builder
			width, height := screen.Size()
			for y := range height {
				for x := range width {
					char, _, _, _ := screen.GetContent(x, y)
					frame.WriteRune(char)
				}
				frame.WriteByte('\n')
			}
			select {
			case drawn <- frame.String():
			default:
			}
		})
		done := make(chan error, 1)
		go func() { done <- app.Run() }()
		t.Cleanup(func() { app.Stop() })
		send := func(key tcell.Key, character rune) {
			app.QueueEvent(tcell.NewEventKey(key, character, tcell.ModNone))
		}
		expect := func(want string) {
			t.Helper()
			timeout := time.NewTimer(5 * time.Second)
			defer timeout.Stop()
			var last string
			for {
				select {
				case last = <-drawn:
					if strings.Contains(last, want) {
						return
					}
				case <-timeout.C:
					t.Fatalf("TUI never showed %q. Last screen:\n%s", want, last)
				}
			}
		}
		quit := func() {
			t.Helper()
			send(tcell.KeyRune, 'q')
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("TUI did not quit")
			}
		}
		return send, expect, quit
	}

	_, expect, quit := start(40, 24)
	expect("startup notice")
	quit()
	cli("add", "start.example")
	_, expect, quit = start(40, 24)
	expect("startup notice")
	quit()

	send, expect, quit := start(40, 24)
	expect("enabled   start.example")

	send(tcell.KeyRune, 'a')
	send(tcell.KeyEnter, 0)
	expect("invalid hostname")
	for _, character := range "www.added.example" {
		send(tcell.KeyRune, character)
	}
	expect("added.example")
	send(tcell.KeyEnter, 0)
	expect("No proxy running")

	send(tcell.KeyRune, 'd')
	expect("added.example is disabled.")
	send(tcell.KeyRune, 'e')
	expect("added.example is enabled.")
	send(tcell.KeyRune, 'd')
	expect("added.example is disabled.")
	if got := cli("list"); got != "added.example\tdisabled\nstart.example\tenabled\n" {
		t.Fatalf("CLI saw %q after TUI edits", got)
	}

	send(tcell.KeyDown, 0)
	send(tcell.KeyRune, 'r')
	expect("y Remove  Esc Cancel")
	send(tcell.KeyEnter, 0)
	expect("Removal canceled.")
	send(tcell.KeyRune, 'r')
	expect("y Remove  Esc Cancel")
	send(tcell.KeyRune, 'y')
	expect("Removed start.example.")
	quit()
	if got := cli("list"); got != "added.example\tdisabled\n" {
		t.Fatalf("CLI saw %q after removal", got)
	}

	send, expect, quit = start(80, 11)
	expect("disabled  added.example")
	cli("enable", "added.example")
	send(tcell.KeyRune, 'f')
	expect("enabled   added.example")
	send(tcell.KeyRune, 'd')
	expect("disabled  added.example")
	quit()

	cli("remove", "added.example")
	cli("add", "payments-api-production-edge-01.example.com")
	cli("add", "payments-api-production-edge-02.example.com")
	send, expect, quit = start(40, 11)
	expect("-01.example.com")
	send(tcell.KeyDown, 0)
	expect("-02.example.com")
	send(tcell.KeyRune, 'd')
	expect("is disabled.")
	quit()
	if got := cli("list"); got != "payments-api-production-edge-01.example.com\tenabled\npayments-api-production-edge-02.example.com\tdisabled\n" {
		t.Fatalf("CLI saw %q after editing a long hostname", got)
	}

	longest := strings.Repeat(strings.Repeat("x", 60)+".", 4) + "example"
	cli("add", longest)
	send, expect, quit = start(40, 11)
	expect("-01.example.com")
	send(tcell.KeyEnd, 0)
	send(tcell.KeyRune, 'r')
	expect("y Remove  Esc Cancel")
	send(tcell.KeyRune, 'y')
	expect("Removed")
	quit()
	if got := cli("list"); strings.Contains(got, longest) {
		t.Fatal("long hostname remained saved after confirmation")
	}

	cli("disable", "payments-api-production-edge-02.example.com")
	setState := startMockControl(t, path)
	setState(proxy.Status{RulesDigest: ""}, http.StatusOK)
	send, expect, quit = start(40, 11)
	expect("-01.example.com")
	send(tcell.KeyRune, 'd')
	expect("Proxy loaded rules. New tab if cached.")
	send(tcell.KeyRune, 'e')
	expect("PAC: new URL.")
	send(tcell.KeyDown, 0)
	expect("-02.example.com")
	send(tcell.KeyRune, 'r')
	expect("y Remove  Esc Cancel")
	send(tcell.KeyRune, 'y')
	expect("Proxy loaded rules. New tab if cached.")
	quit()
	if got := cli("list"); strings.Contains(got, "payments-api-production-edge-02.example.com") {
		t.Fatal("disabled domain remained saved after removal")
	}
}
