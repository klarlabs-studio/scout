package browse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"go.klarlabs.de/scout/internal/cdp"
	"go.klarlabs.de/scout/internal/launcher"
)

// silentBrowser accepts every command and answers none. asked counts them.
func silentBrowser(t *testing.T) (conn *cdp.Conn, asked *atomic.Int32) {
	t.Helper()
	asked = &atomic.Int32{}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if json.Valid(data) {
				asked.Add(1)
			}
		}
	}))
	t.Cleanup(srv.Close)
	conn, err := cdp.Dial("ws" + strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, asked
}

func shortCloseGrace(t *testing.T) {
	t.Helper()
	old := closeGrace
	closeGrace = 300 * time.Millisecond
	t.Cleanup(func() { closeGrace = old })
}

// TestSleepingProcess is not a test: it is the process that stands in for a
// Chrome that does not exit when it is asked to.
func TestSleepingProcess(t *testing.T) {
	if os.Getenv("SCOUT_TEST_SLEEPING_PROCESS") != "1" {
		t.Skip("helper process")
	}
	time.Sleep(time.Minute)
}

func sleepingProcess(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSleepingProcess$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), "SCOUT_TEST_SLEEPING_PROCESS=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

func endsWithin(t *testing.T, limit time.Duration, what string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("%s did not end within %v", what, limit)
		return nil
	}
}

// Close hung for as long as the program ran when Chrome accepted
// Browser.close and never answered (#116).
func TestCloseEndsTheBrowserItStartedWhenItIsSilent(t *testing.T) {
	shortCloseGrace(t)
	conn, asked := silentBrowser(t)
	cmd := sleepingProcess(t)
	e := &Engine{conn: conn, browser: launcher.ForProcess(cmd)}
	if err := endsWithin(t, 5*time.Second, "Close", e.Close); err != nil {
		t.Errorf("close: %v", err)
	}
	if asked.Load() != 1 {
		t.Errorf("the browser was asked %d times to close, want 1", asked.Load())
	}
	if cmd.ProcessState == nil {
		t.Error("the browser process still runs")
	}
}

// A browser that Scout only connected to belongs to someone else.
func TestCloseLeavesABrowserItDidNotStartRunning(t *testing.T) {
	shortCloseGrace(t)
	conn, _ := silentBrowser(t)
	foreign := sleepingProcess(t)
	exited := make(chan struct{})
	go func() { _ = foreign.Wait(); close(exited) }()
	e := &Engine{conn: conn, remoteBrowserContextID: "ctx", ownsRemoteBrowserContext: true}
	if err := endsWithin(t, 5*time.Second, "Close", e.Close); err == nil {
		t.Error("the context was not confirmed to be closed, and Close says nothing")
	}
	select {
	case <-exited:
		t.Error("a process that Scout did not start was ended")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestPageCloseEndsWhenTheBrowserIsSilent(t *testing.T) {
	shortCloseGrace(t)
	for name, closeTarget := range map[string]bool{"close": true, "detach": false} {
		t.Run(name, func(t *testing.T) {
			conn, _ := silentBrowser(t)
			ctx, cancel := context.WithCancel(context.Background())
			p := &Page{conn: conn, targetID: "t1", sessionID: "s1", ctx: ctx, cancel: cancel, closeTarget: closeTarget}
			if err := endsWithin(t, 5*time.Second, "Page.Close", p.Close); err == nil {
				t.Error("the page was not confirmed to be closed, and Close says nothing")
			}
		})
	}
}
