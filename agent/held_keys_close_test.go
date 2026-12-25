package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// heldKeySession holds "b" on a page that answers a key-up only after delay,
// as Chrome does while the page's keyup handler runs. A negative delay never
// answers. released counts the key-ups that were answered.
func heldKeySession(t *testing.T, delay time.Duration) (s *Session, released *atomic.Int32) {
	t.Helper()
	released = &atomic.Int32{}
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
				Params struct {
					Type string `json:"type"`
				} `json:"params"`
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
			case "Input.dispatchKeyEvent":
				if req.Params.Type != "keyUp" {
					break
				}
				if delay < 0 {
					continue
				}
				time.Sleep(delay)
				released.Add(1)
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
	s.heldKeys = []string{"b"}
	return s, released
}

// Chrome answers a key-up when the page has handled it. A page that takes
// longer than a second lost its keyup, and Close said nothing (#116).
func TestCloseWaitsForASlowKeyRelease(t *testing.T) {
	s, released := heldKeySession(t, 1300*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.CloseContext(ctx); err != nil {
		t.Errorf("close: %v", err)
	}
	if released.Load() != 1 {
		t.Errorf("Close returned before the page had handled the release")
	}
}

// A page that never confirms the release must not hold Close for its whole
// deadline, and the caller learns that the key may still be down.
func TestCloseReportsAKeyThatWasNotReleased(t *testing.T) {
	s, _ := heldKeySession(t, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	err := s.CloseContext(ctx)
	if err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("error = %v, want one that names the key", err)
	}
	if ctx.Err() != nil {
		t.Errorf("Close used its whole deadline (%v) on the key", time.Since(started))
	}
}
