package chrome

// cdpConnExecutor and dialPageTarget are exercised here against a hermetic
// CDP page-target stand-in: a local gobwas/ws WebSocket server speaking just
// enough of the Chrome DevTools Protocol for Runtime.evaluate. This is the
// only suite that runs the real executor — every other transport test
// injects a fakeTabExecutor — so without it the executor's goroutines (the
// context watcher, the reply-ID matching loop, the double-close-safe Close)
// would never execute under the race detector.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

// fakeCDPTargetID makes the dial URL look like a real page-target WebSocket.
const fakeCDPTargetID = "FAKECDPTARGET0000000000000000000A"

// cdpFrame is the wire shape the stand-in decodes from client requests.
type cdpFrame struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// cdpFrameLog records every request the stand-in received, safe for the
// test goroutine to read while the connection goroutine writes.
type cdpFrameLog struct {
	mu     sync.Mutex
	frames []cdpFrame
}

func (l *cdpFrameLog) record(f cdpFrame) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.frames = append(l.frames, f)
}

func (l *cdpFrameLog) all() []cdpFrame {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]cdpFrame(nil), l.frames...)
}

// newFakeCDPPageTarget starts a hermetic CDP page-target server and returns
// its ws:// URL. handle runs once per decoded client request inside the
// connection's goroutine: send writes a raw CDP frame (reply or event) back
// to the client, and returning false drops the connection.
func newFakeCDPPageTarget(t *testing.T, handle func(req cdpFrame, send func(frame string)) bool) (string, *cdpFrameLog) {
	t.Helper()
	log := &cdpFrameLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, _, err := ws.UpgradeHTTP(r, w)
		if err != nil {
			return
		}
		defer conn.Close()
		send := func(frame string) {
			_ = wsutil.WriteServerText(conn, []byte(frame))
		}
		for {
			buf, err := wsutil.ReadClientText(rw)
			if err != nil {
				return
			}
			var req cdpFrame
			if err := json.Unmarshal(buf, &req); err != nil {
				return
			}
			log.record(req)
			if !handle(req, send) {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/page/" + fakeCDPTargetID
	return wsURL, log
}

// TestDialPageTarget_CDPConnExecutor drives the production CDP executor
// (dialPageTarget + cdpConnExecutor) over a real WebSocket round-trip: the
// success path with an interleaved event frame, protocol error replies,
// JavaScript exceptions, mid-read context cancellation (the watcher closing
// the socket under a blocked read), server-side connection loss, and the
// closed-connection lifecycle.
func TestDialPageTarget_CDPConnExecutor(t *testing.T) {
	t.Run("eval success skips interleaved event and matches reply by id", func(t *testing.T) {
		wsURL, log := newFakeCDPPageTarget(t, func(req cdpFrame, send func(string)) bool {
			// An event frame carries no id: the executor must skip it and
			// keep reading until the reply whose id matches its message.
			send(`{"method":"Runtime.consoleAPICalled","params":{}}`)
			send(fmt.Sprintf(`{"id":%d,"result":{"result":{"type":"number","value":4}}}`, req.ID))
			return true
		})
		exec, err := dialPageTarget(context.Background(), wsURL)
		if err != nil {
			t.Fatalf("dialPageTarget: %v", err)
		}
		defer exec.Close()

		var out any
		if err := exec.Eval(context.Background(), "2+2", &out); err != nil {
			t.Fatalf("Eval: %v", err)
		}
		if out != float64(4) {
			t.Errorf("result = %#v, want 4", out)
		}

		frames := log.all()
		if len(frames) != 1 {
			t.Fatalf("server received %d requests, want 1", len(frames))
		}
		if frames[0].Method != "Runtime.evaluate" {
			t.Errorf("method = %q, want Runtime.evaluate", frames[0].Method)
		}
		var params map[string]any
		if err := json.Unmarshal(frames[0].Params, &params); err != nil {
			t.Fatalf("decoding params: %v", err)
		}
		if params["expression"] != "2+2" {
			t.Errorf("expression = %#v, want %q", params["expression"], "2+2")
		}
		if v, ok := params["awaitPromise"].(bool); !ok || !v {
			t.Errorf("awaitPromise = %#v, want true", params["awaitPromise"])
		}
		if v, ok := params["returnByValue"].(bool); !ok || !v {
			t.Errorf("returnByValue = %#v, want true", params["returnByValue"])
		}
	})

	t.Run("CDP error reply", func(t *testing.T) {
		wsURL, _ := newFakeCDPPageTarget(t, func(req cdpFrame, send func(string)) bool {
			send(fmt.Sprintf(`{"id":%d,"error":{"code":-32000,"message":"boom"}}`, req.ID))
			return true
		})
		exec, err := dialPageTarget(context.Background(), wsURL)
		if err != nil {
			t.Fatalf("dialPageTarget: %v", err)
		}
		defer exec.Close()

		var out any
		err = exec.Eval(context.Background(), "2+2", &out)
		if err == nil || !strings.Contains(err.Error(), "CDP Runtime.evaluate error (-32000): boom") {
			t.Errorf("Eval error = %v, want %q", err, "CDP Runtime.evaluate error (-32000): boom")
		}
	})

	t.Run("JavaScript exception surfaces as an error", func(t *testing.T) {
		wsURL, _ := newFakeCDPPageTarget(t, func(req cdpFrame, send func(string)) bool {
			send(fmt.Sprintf(`{"id":%d,"result":{"result":{"type":"object"},"exceptionDetails":{"exceptionId":1,"text":"Uncaught ReferenceError: x is not defined","lineNumber":3,"columnNumber":5}}}`, req.ID))
			return true
		})
		exec, err := dialPageTarget(context.Background(), wsURL)
		if err != nil {
			t.Fatalf("dialPageTarget: %v", err)
		}
		defer exec.Close()

		var out any
		err = exec.Eval(context.Background(), "x", &out)
		if err == nil || !strings.Contains(err.Error(), "JavaScript exception in Slack tab") || !strings.Contains(err.Error(), "Uncaught") {
			t.Errorf("Eval error = %v, want a JavaScript exception error", err)
		}
	})

	t.Run("context cancellation mid-read closes the connection", func(t *testing.T) {
		wsURL, log := newFakeCDPPageTarget(t, func(req cdpFrame, send func(string)) bool {
			// Never reply: the executor blocks in its read loop until the
			// context watcher closes the WebSocket from underneath it.
			return true
		})
		exec, err := dialPageTarget(context.Background(), wsURL)
		if err != nil {
			t.Fatalf("dialPageTarget: %v", err)
		}
		defer exec.Close()

		ctx, cancel := context.WithCancel(context.Background())
		evalDone := make(chan error, 1)
		go func() {
			var out any
			evalDone <- exec.Eval(ctx, "2+2", &out)
		}()

		// Wait until the server holds the request, so cancellation lands
		// while the executor is blocked in its read loop, not before Eval
		// starts.
		deadline := time.Now().Add(10 * time.Second)
		for len(log.all()) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("server never received the evaluate request")
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()

		select {
		case err := <-evalDone:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Eval error = %v, want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Eval did not return after context cancellation")
		}

		cdpExec := exec.(*cdpConnExecutor)
		if !cdpExec.closed {
			t.Error("executor not marked closed after context cancellation")
		}
		var out any
		if err := exec.Eval(context.Background(), "2+2", &out); err == nil || !strings.Contains(err.Error(), "Chrome tab CDP connection is closed") {
			t.Errorf("Eval after cancellation: %v, want the closed-connection error", err)
		}
		if err := exec.Close(); err != nil {
			t.Errorf("Close() after cancellation = %v, want nil (idempotent)", err)
		}
	})

	t.Run("server close surfaces a non-auth read error", func(t *testing.T) {
		wsURL, _ := newFakeCDPPageTarget(t, func(req cdpFrame, send func(string)) bool {
			// Dropping the connection without replying makes the executor's
			// read fail while its context is alive — this must read as a
			// transport error, never as a cancellation.
			return false
		})
		exec, err := dialPageTarget(context.Background(), wsURL)
		if err != nil {
			t.Fatalf("dialPageTarget: %v", err)
		}
		defer exec.Close()

		var out any
		err = exec.Eval(context.Background(), "2+2", &out)
		if err == nil || !strings.Contains(err.Error(), "reading Runtime.evaluate reply") {
			t.Errorf("Eval error = %v, want a read error", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("server-side close misclassified as context cancellation: %v", err)
		}
	})

	t.Run("eval after close", func(t *testing.T) {
		wsURL, _ := newFakeCDPPageTarget(t, func(req cdpFrame, send func(string)) bool { return true })
		exec, err := dialPageTarget(context.Background(), wsURL)
		if err != nil {
			t.Fatalf("dialPageTarget: %v", err)
		}
		if err := exec.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		var out any
		if err := exec.Eval(context.Background(), "2+2", &out); err == nil || !strings.Contains(err.Error(), "Chrome tab CDP connection is closed") {
			t.Errorf("Eval after Close: %v, want the closed-connection error", err)
		}
		if err := exec.Close(); err != nil {
			t.Errorf("second Close() = %v, want nil (idempotent)", err)
		}
	})

	t.Run("dial failure wraps the websocket error", func(t *testing.T) {
		// Reserve a loopback port, then release it so nothing listens there.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("reserving loopback port: %v", err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		if err := l.Close(); err != nil {
			t.Fatalf("releasing loopback port: %v", err)
		}

		_, err = dialPageTarget(context.Background(), fmt.Sprintf("ws://127.0.0.1:%d/devtools/page/%s", port, fakeCDPTargetID))
		if err == nil || !strings.Contains(err.Error(), "dialing Chrome tab websocket") {
			t.Errorf("dialPageTarget error = %v, want the wrapped websocket dial error", err)
		}
	})
}
