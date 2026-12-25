package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Chrome does not answer a command that is still open when its session is
// detached. The caller waited for its whole deadline, minutes in the worst
// case (#116). Commands of other sessions are not affected.
func TestDetachedSessionEndsItsOpenCalls(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		var other int64
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var req Message
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			if req.SessionID == "other" {
				other = req.ID
				continue
			}
			_ = ws.WriteJSON(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "closing"}})
			time.Sleep(100 * time.Millisecond)
			_ = ws.WriteJSON(map[string]any{"id": other, "result": map[string]any{"ok": true}})
		}
	}))
	defer srv.Close()
	conn, err := Dial("ws" + strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	other := make(chan error, 1)
	go func() {
		_, err := conn.CallSessionCtx(ctx, "other", "Runtime.evaluate", nil)
		other <- err
	}()
	time.Sleep(50 * time.Millisecond)

	started := time.Now()
	_, err = conn.CallSessionCtx(ctx, "closing", "Input.dispatchMouseEvent", nil)
	if took := time.Since(started); took > time.Second {
		t.Errorf("the call took %v", took)
	}
	// The page may have received the command before it closed.
	var unknown *DispatchOutcomeUnknownError
	if !errors.As(err, &unknown) || !strings.Contains(err.Error(), "target closed") {
		t.Errorf("error = %v, want an unknown outcome that names the closed target", err)
	}
	if err := <-other; err != nil {
		t.Errorf("a call of another session failed: %v", err)
	}
}
