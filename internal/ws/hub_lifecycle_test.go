package ws_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/ptijjo/optiligne_back/internal/guidance"
	"github.com/ptijjo/optiligne_back/internal/ws"
)

type lifecycleClock struct{ now time.Time }

func (c lifecycleClock) Now() time.Time { return c.now }

func lifecycleServer(t *testing.T, expired bool) (*guidance.Service, string, string) {
	t.Helper()
	now := time.Unix(1700000000, 0)
	svc := guidance.NewService(nil, lifecycleClock{now}, 80, "")
	seen := now
	if expired {
		seen = now.Add(-guidance.SessionIdleTTL - time.Second)
	}
	svc.PutSessionForTest(&guidance.Session{ID: "sess1", TripID: "trip1", LastSeen: seen, PrevFrac: 0.4})
	r := gin.New()
	ws.NewHub(svc, "").RegisterRoutes(r)
	guidance.NewHandler(svc).RegisterRoutes(r)
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	return svc, server.URL, "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/guidance?session_id=sess1"
}

func lifecycleDial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	c, resp, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).Dial(url, nil)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// A normal close handshake followed by EOF allows the handler to finish.
func lifecycleDisconnect(t *testing.T, c *websocket.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			break
		}
	}
	_ = c.Close()
}

func TestHubDisconnectPreservesSession(t *testing.T) {
	svc, _, url := lifecycleServer(t, false)
	c := lifecycleDial(t, url)
	lifecycleDisconnect(t, c)
	// The old implementation ends the session immediately after closing the transport.
	// Observe for a bounded interval to allow deferred server cleanup to complete.
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !svc.SessionExists("sess1") || !svc.HasActiveTrip("trip1") {
			t.Fatal("disconnect removed session or administrative lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	lifecycleDial(t, url)
}

func TestHubRejectsConcurrentConnection(t *testing.T) {
	_, _, url := lifecycleServer(t, false)
	lifecycleDial(t, url)
	c, resp, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).Dial(url, nil)
	if c != nil {
		_ = c.Close()
	}
	if resp != nil {
		defer resp.Body.Close()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected HTTP 409 for concurrent connection, got response=%v err=%v", resp, err)
	}
}

func TestHubRejectsExpiredSession(t *testing.T) {
	svc, _, url := lifecycleServer(t, true)
	c, resp, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).Dial(url, nil)
	if c != nil {
		_ = c.Close()
	}
	if resp != nil {
		defer resp.Body.Close()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected HTTP 404, got response=%v err=%v", resp, err)
	}
	if svc.HasActiveTrip("trip1") {
		t.Fatal("expired session still blocks admin")
	}
}

func TestHubExplicitDeleteEndsSession(t *testing.T) {
	svc, base, url := lifecycleServer(t, false)
	lifecycleDial(t, url)
	req, err := http.NewRequest(http.MethodDelete, base+"/guidance/sessions/sess1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE status %d", resp.StatusCode)
	}
	if svc.SessionExists("sess1") || svc.HasActiveTrip("trip1") {
		t.Fatal("DELETE did not release session")
	}
}
