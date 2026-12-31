package ws_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/ptijjo/optiligne_back/internal/guidance"
	"github.com/ptijjo/optiligne_back/internal/ws"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestM321HubCorrelation(t *testing.T) {
	first, second := correlationSockets(t)
	const capturedAt = int64(1700000000123)

	t.Run("séquences distinctes pour le même timestamp", func(t *testing.T) {
		writeCorrelationFrame(t, first, fmt.Sprintf(`{"type":"position","lat":49,"lon":6.2,"ts":%d,"fix_seq":41}`, capturedAt))
		writeCorrelationFrame(t, first, fmt.Sprintf(`{"type":"position","lat":49,"lon":6.6,"ts":%d,"fix_seq":42}`, capturedAt))
		checkCorrelation(t, readCorrelationFrame(t, first), 0.2, 41, capturedAt)
		checkCorrelation(t, readCorrelationFrame(t, first), 0.6, 42, capturedAt)
	})

	t.Run("séquence réutilisable dans une autre session", func(t *testing.T) {
		writeCorrelationFrame(t, second, fmt.Sprintf(`{"type":"position","lat":49,"lon":7.3,"ts":%d,"fix_seq":41}`, capturedAt+1))
		checkCorrelation(t, readCorrelationFrame(t, second), 0.3, 41, capturedAt+1)
	})

	t.Run("client historique après une réponse corrélée", func(t *testing.T) {
		writeCorrelationFrame(t, first, fmt.Sprintf(`{"type":"position","lat":49,"lon":6.7,"ts":%d}`, capturedAt))
		checkUncorrelated(t, readCorrelationFrame(t, first), 0.7)
	})

	for _, tc := range []struct{ name, fields string }{
		{"timestamp absent", `,"fix_seq":43`},
		{"timestamp nul", `,"fix_seq":43,"ts":null`},
		{"timestamp zéro", `,"fix_seq":43,"ts":0`},
		{"séquence nulle", `,"fix_seq":null,"ts":1700000000123`},
		{"séquence zéro", `,"fix_seq":0,"ts":1700000000123`},
		{"séquence négative", `,"fix_seq":-1,"ts":1700000000123`},
		{"séquence fractionnaire", `,"fix_seq":43.5,"ts":1700000000123`},
		{"séquence texte", `,"fix_seq":"43","ts":1700000000123`},
		{"séquence hors entier sûr JavaScript", `,"fix_seq":9007199254740992,"ts":1700000000123`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Une position historiquement valide reste évaluable, sans écho partiel.
			writeCorrelationFrame(t, first, `{"type":"position","lat":49,"lon":6.8`+tc.fields+`}`)
			checkUncorrelated(t, readCorrelationFrame(t, first), 0.8)
		})
	}

	t.Run("timestamp texte rejeté comme historiquement", func(t *testing.T) {
		writeCorrelationFrame(t, first, `{"type":"position","lat":49,"lon":6.9,"fix_seq":43,"ts":"1700000000123"}`)
		writeCorrelationFrame(t, first, `{"type":"position","lat":49,"lon":6.8,"ts":1700000000123}`)
		checkUncorrelated(t, readCorrelationFrame(t, first), 0.8)
	})
}

type correlationFrame struct {
	Type string  `json:"type"`
	Frac float64 `json:"frac"`
	raw  map[string]json.RawMessage
}

func writeCorrelationFrame(t *testing.T, c *websocket.Conn, frame string) {
	t.Helper()
	if err := c.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
		t.Fatal(err)
	}
}

func readCorrelationFrame(t *testing.T, c *websocket.Conn) correlationFrame {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, data, err := c.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var result correlationFrame
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &result.raw); err != nil {
		t.Fatal(err)
	}
	return result
}

func checkCorrelation(t *testing.T, got correlationFrame, frac float64, seq, ts int64) {
	t.Helper()
	checkGuidanceFraction(t, got, frac)
	for key, want := range map[string]int64{"fix_seq": seq, "fix_ts": ts} {
		raw, exists := got.raw[key]
		var number int64
		if !exists || json.Unmarshal(raw, &number) != nil || number != want {
			t.Errorf("%s = %s ; attendu %d", key, raw, want)
		}
	}
}

func checkUncorrelated(t *testing.T, got correlationFrame, frac float64) {
	t.Helper()
	checkGuidanceFraction(t, got, frac)
	for _, key := range []string{"fix_seq", "fix_ts"} {
		if raw, exists := got.raw[key]; exists {
			t.Errorf("%s doit être absent ; reçu %s", key, raw)
		}
	}
}

func checkGuidanceFraction(t *testing.T, got correlationFrame, frac float64) {
	t.Helper()
	if got.Type != "guidance" || got.Frac != frac {
		t.Errorf("type=%q frac=%v ; attendu guidance avec frac=%v", got.Type, got.Frac, frac)
	}
}

func correlationSockets(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	pool := sql.OpenDB(correlationConnector{})
	t.Cleanup(func() { _ = pool.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1700000001000)
	svc := guidance.NewService(db, lifecycleClock{now}, 80, "")
	for _, id := range []string{"a", "b"} {
		svc.PutSessionForTest(&guidance.Session{ID: id, LastSeen: now, FeedVersionID: "feed-" + id, ShapeID: "shape-" + id})
	}
	router := gin.New()
	ws.NewHub(svc, "").RegisterRoutes(router)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/guidance?session_id="
	return lifecycleDial(t, url+"a"), lifecycleDial(t, url+"b")
}

// Seul le résultat SQL du snap est simulé ; le WS, le service et la
// sérialisation de la réponse sont ceux de production.
type correlationConnector struct{}
type correlationConn struct{ driver.Conn }
type correlationRows struct{ values []driver.Value }

func (correlationConnector) Connect(context.Context) (driver.Conn, error) {
	return correlationConn{}, nil
}
func (correlationConnector) Driver() driver.Driver { return nil }
func (correlationConn) Close() error               { return nil }
func (correlationConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(query, "ST_LineLocatePoint") || len(args) != 6 {
		return nil, fmt.Errorf("requête inattendue : %s", query)
	}
	fractions := map[driver.Value]float64{6.2: 0.2, 6.6: 0.6, 6.7: 0.7, 6.8: 0.8, 6.9: 0.9, 7.3: 0.3}
	frac, exists := fractions[args[0].Value]
	wantFeed, wantShape := "feed-a", "shape-a"
	if frac == 0.3 {
		wantFeed, wantShape = "feed-b", "shape-b"
	}
	if !exists || args[4].Value != wantFeed || args[5].Value != wantShape {
		return nil, fmt.Errorf("position ou périmètre inattendu : %v", args)
	}
	return &correlationRows{values: []driver.Value{frac, float64(2)}}, nil
}
func (*correlationRows) Columns() []string { return []string{"frac", "offset_m"} }
func (*correlationRows) Close() error      { return nil }
func (r *correlationRows) Next(dst []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}
