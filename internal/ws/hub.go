package ws

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/ptijjo/optiligne_back/internal/guidance"
)

const writeQueueSize = 16
const pongWait = 75 * time.Second
const maxSafeFixSeq = 1<<53 - 1

type incoming struct {
	Type    string          `json:"type"`
	Lat     float64         `json:"lat"`
	Lon     float64         `json:"lon"`
	TS      int64           `json:"ts"`
	Heading float64         `json:"heading"`
	FixSeq  json.RawMessage `json:"fix_seq"`
}
type outgoing struct {
	Type             string  `json:"type"`
	Frac             float64 `json:"frac"`
	OffsetM          float64 `json:"offset_m"`
	NextStop         string  `json:"next_stop"`
	NextStopSequence *int    `json:"next_stop_sequence,omitempty"`
	DelayS           int     `json:"delay_s"`
	TravelS          int     `json:"travel_s"`
	State            string  `json:"state"`
	FixSeq           int64   `json:"fix_seq,omitempty"`
	FixTS            int64   `json:"fix_ts,omitempty"`
}

// Hub gère les connexions WS.
type Hub struct {
	svc       *guidance.Service
	origins   map[string]struct{}
	upgrader  websocket.Upgrader
	mu        sync.Mutex
	connected map[string]struct{}
}

func NewHub(svc *guidance.Service, allowedOrigins string) *Hub {
	allow := map[string]struct{}{}
	for _, o := range strings.Split(allowedOrigins, ",") {
		o = strings.TrimSpace(o)
		if o != "" {
			allow[o] = struct{}{}
		}
	}
	h := &Hub{svc: svc, origins: allow, connected: make(map[string]struct{})}
	h.upgrader = websocket.Upgrader{
		ReadBufferSize: 1024, WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			if origin == "" || len(allow) == 0 {
				return true
			}
			_, ok := allow[origin]
			return ok
		},
	}
	return h
}

// RegisterRoutes monte GET /ws/guidance.
func (h *Hub) RegisterRoutes(r *gin.Engine) { r.GET("/ws/guidance", h.serve) }

func (h *Hub) reserve(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.connected[sessionID]; exists {
		return false
	}
	h.connected[sessionID] = struct{}{}
	return true
}
func (h *Hub) release(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.connected, sessionID)
}

func (h *Hub) serve(c *gin.Context) {
	sessionID := c.Query("session_id")
	if sessionID == "" || !h.svc.SessionExists(sessionID) {
		c.Status(http.StatusNotFound)
		return
	}
	if !h.reserve(sessionID) {
		c.Status(http.StatusConflict)
		return
	}
	defer h.release(sessionID)
	if !h.svc.SessionExists(sessionID) {
		c.Status(http.StatusNotFound)
		return
	}
	conn, err := h.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(4096)
	if err := conn.SetReadDeadline(time.Now().Add(pongWait)); err != nil {
		_ = conn.Close()
		return
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) })
	out := make(chan []byte, writeQueueSize)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer conn.Close()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case msg := <-out:
				if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
					return
				}
				if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
					return
				}
			case <-ticker.C:
				if !h.svc.SessionExists(sessionID) {
					return
				}
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					return
				}
			}
		}
	}()
	defer func() {
		close(done)
		_ = conn.Close()
		wg.Wait()
		// La session métier survit à la coupure. DELETE et le TTL restent responsables de sa fin.
	}()
	var lastTS int64
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if !h.svc.SessionExists(sessionID) {
			return
		}
		var msg incoming
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Type != "position" {
			continue
		}
		if msg.Lat < -90 || msg.Lat > 90 || msg.Lon < -180 || msg.Lon > 180 {
			continue
		}
		if msg.TS > 0 && msg.TS < lastTS {
			continue
		}
		lastTS = msg.TS
		g, err := h.svc.Update(c.Request.Context(), sessionID, msg.Lat, msg.Lon)
		if err != nil {
			continue
		}
		reply := outgoing{
			Type: "guidance", Frac: g.Frac, OffsetM: g.OffsetM, NextStop: g.NextStop,
			NextStopSequence: g.NextStopSequence, DelayS: g.DelayS, TravelS: g.TravelS, State: g.State,
		}
		// An invalid optional extension must not invalidate a legacy position.
		var seq int64
		if msg.TS > 0 && len(msg.FixSeq) != 0 &&
			json.Unmarshal(msg.FixSeq, &seq) == nil && seq > 0 && seq <= maxSafeFixSeq {
			reply.FixSeq, reply.FixTS = seq, msg.TS
		}
		payload, _ := json.Marshal(reply)
		_ = Enqueue(out, payload)
	}
}
