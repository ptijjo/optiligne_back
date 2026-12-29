package ws_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func reconnectEventually(t *testing.T, url string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		c, resp, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).Dial(url, nil)
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
			return
		}
		if resp != nil {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("unexpected reconnect status: %d", resp.StatusCode)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("reconnect timeout: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestHubUpgradeFailureReleasesReservation(t *testing.T) {
	svc, base, url := lifecycleServer(t, false)
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(base + "/ws/guidance?session_id=sess1")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
	reconnectEventually(t, url, 2*time.Second)
	if !svc.SessionExists("sess1") {
		t.Fatal("session lost after failed upgrade")
	}
}

func TestHubAbruptDisconnectPreservesSession(t *testing.T) {
	svc, _, url := lifecycleServer(t, false)
	c := lifecycleDial(t, url)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	reconnectEventually(t, url, 2*time.Second)
	if !svc.SessionExists("sess1") || !svc.HasActiveTrip("trip1") {
		t.Fatal("session or lock lost")
	}
}

func TestHubSilentPeerAllowsReconnect(t *testing.T) {
	if testing.Short() {
		t.Skip("real 75-second heartbeat deadline")
	}
	svc, _, url := lifecycleServer(t, false)
	// No read loop: Gorilla does not process Ping or send Pong.
	lifecycleDial(t, url)
	reconnectEventually(t, url, 85*time.Second)
	if !svc.SessionExists("sess1") || !svc.HasActiveTrip("trip1") {
		t.Fatal("session or lock lost after heartbeat timeout")
	}
}
