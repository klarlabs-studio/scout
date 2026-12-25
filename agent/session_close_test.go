package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	browse "go.klarlabs.de/scout"
)

// closingBrowser closes the browser it wraps and then answers err, as an
// engine does whose Chrome process could not be cleaned up.
type closingBrowser struct {
	browse.Browser
	err    error
	closed int
}

func (b *closingBrowser) CloseContext(ctx context.Context) error {
	b.closed++
	return errors.Join(b.Browser.(interface{ CloseContext(context.Context) error }).CloseContext(ctx), b.err)
}

// localSession is a session with an open page that owns its browser, over a
// fake CDP endpoint. closeTargets counts the Target.closeTarget calls.
func localSession(t *testing.T, browserErr error) (s *Session, browser *closingBrowser, closeTargets *atomic.Int32) {
	t.Helper()
	closeTargets = &atomic.Int32{}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		for {
			_, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(msg, &req) != nil {
				continue
			}
			result := map[string]any{}
			switch req.Method {
			case "Target.getTargets":
				result["targetInfos"] = []any{map[string]any{"targetId": "t1", "type": "page"}}
			case "Target.attachToTarget":
				result["sessionId"] = "session-1"
			case "Target.closeTarget":
				closeTargets.Add(1)
				result["success"] = true
			}
			if ws.WriteJSON(map[string]any{"id": req.ID, "result": result}) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	s, err := NewSessionContext(context.Background(), SessionConfig{RemoteCDP: "ws" + strings.TrimPrefix(srv.URL, "http"), AllowPrivateIPs: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensurePage(); err != nil {
		t.Fatal(err)
	}
	browser = &closingBrowser{Browser: s.browser, err: browserErr}
	s.browser = browser
	s.remoteBrowserURL = "" // Scout launched it
	return s, browser, closeTargets
}

// Closing the browser closes its pages. Closing the page as well, over the
// connection that went with the browser, reported every clean shutdown as
// failed (#109).
func TestCloseOfALocalBrowserDoesNotCloseItsPageAgain(t *testing.T) {
	s, browser, closeTargets := localSession(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.CloseContext(ctx); err != nil {
		t.Errorf("a clean shutdown failed: %v", err)
	}
	if browser.closed != 1 || closeTargets.Load() != 0 {
		t.Errorf("browser closed %d times, page %d times; want 1 and 0", browser.closed, closeTargets.Load())
	}
}

// A browser that could not be cleaned up may have left Chrome behind.
func TestCloseReportsABrowserThatWasNotCleanedUp(t *testing.T) {
	left := errors.New("Chrome is still running")
	s, _, _ := localSession(t, left)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.CloseContext(ctx); !errors.Is(err, left) {
		t.Errorf("error = %v, want the browser's", err)
	}
}

// A session closed while it records stops the capture loop, which would
// otherwise tick for as long as the process runs.
func TestCloseStopsARunningRecording(t *testing.T) {
	s, _, _ := localSession(t, nil)
	captureCtx, captureCancel := context.WithCancel(context.Background())
	defer captureCancel()
	rec := &screenRecording{session: s, fps: 50, framesDir: t.TempDir(), stop: make(chan struct{}), done: make(chan struct{}),
		captureCtx: captureCtx, captureCancel: captureCancel}
	s.screenRec = rec
	go rec.captureLoop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.CloseContext(ctx)
	select {
	case <-rec.done:
	default:
		t.Error("the capture loop still runs")
	}
}
