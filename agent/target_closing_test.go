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
)

// closingTargetSession has a page that another client closes: once closing is
// set, its evaluations fail with evalErr, while the browser goes on listing
// the target for the next listed inventories. An empty evalErr is a page that
// is detached without an answer.
func closingTargetSession(t *testing.T, evalErr string, listed int32) (s *Session, closing *atomic.Bool) {
	t.Helper()
	closing = &atomic.Bool{}
	left := &atomic.Int32{}
	left.Store(listed)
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
			reply := map[string]any{"id": req.ID}
			result := map[string]any{}
			switch req.Method {
			case "Target.getTargets":
				if !closing.Load() || left.Add(-1) >= 0 {
					result["targetInfos"] = []any{map[string]any{"targetId": "t1", "type": "page"}}
				} else {
					result["targetInfos"] = []any{}
				}
			case "Target.attachToTarget":
				result["sessionId"] = "session-1"
			case "Runtime.evaluate":
				if closing.Load() && evalErr == "" {
					_ = ws.WriteJSON(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": "session-1"}})
					continue
				}
				if closing.Load() {
					reply["error"] = map[string]any{"code": -32000, "message": evalErr}
				}
			}
			if reply["error"] == nil {
				reply["result"] = result
			}
			if ws.WriteJSON(reply) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	s, err := NewSessionContext(context.Background(), SessionConfig{RemoteCDP: "ws" + strings.TrimPrefix(srv.URL, "http"), AllowPrivateIPs: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.ensurePage(); err != nil {
		t.Fatal(err)
	}
	return s, closing
}

// A tab closed by another client stays listed for a moment after its page has
// stopped answering. An action in that moment reported a missing selector, so
// the caller looked for a better selector on a page that no longer exists
// (#116).
func TestActionsOnAClosingTargetReportItGone(t *testing.T) {
	actions := map[string]func(context.Context, *Session) error{
		"click": func(ctx context.Context, s *Session) error {
			_, err := s.ClickWithPostconditionContext(ctx, "#b", Postcondition{}, false)
			return err
		},
		"type":    func(ctx context.Context, s *Session) error { _, err := s.TypeContext(ctx, "#b", "x"); return err },
		"extract": func(ctx context.Context, s *Session) error { _, err := s.ExtractContext(ctx, "#b"); return err },
		"wait":    func(ctx context.Context, s *Session) error { return s.WaitForContext(ctx, "#b") },
	}
	for _, evalErr := range []string{"Session with given id not found.", "some other error", ""} {
		for name, act := range actions {
			t.Run(name+"/"+evalErr, func(t *testing.T) {
				s, closing := closingTargetSession(t, evalErr, 3)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				closing.Store(true)
				started := time.Now()
				err := act(ctx, s)
				if took := time.Since(started); took > 2*time.Second {
					t.Errorf("the answer took %v", took)
				}
				var opErr *OperationError
				if !errors.As(err, &opErr) || opErr.Cause != "target_gone" || opErr.TargetID != "t1" || opErr.RecoveryHint == "" {
					t.Errorf("error = %T %v, want a structured target_gone for t1", err, err)
				}
			})
		}
	}
}

// A page that fails to answer and is still open is not called gone, and the
// browser's own error stays readable.
func TestAFailingPageThatIsStillOpenIsNotCalledGone(t *testing.T) {
	s, closing := closingTargetSession(t, "Internal error", 1<<30)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	closing.Store(true)
	_, err := s.ClickWithPostconditionContext(ctx, "#b", Postcondition{}, false)
	if err == nil || isTargetGoneError(err) {
		t.Fatalf("error = %v, want one that does not call the target gone", err)
	}
	for e := err; ; {
		if strings.Contains(e.Error(), "Internal error") {
			break
		}
		if e = errors.Unwrap(e); e == nil {
			t.Fatalf("error = %v, and the browser's reason is lost", err)
		}
	}
}
