package webapp

import (
	"ashokshau/tg-web/internal/cache"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	tgwebapp "github.com/AshokShau/gotdbot/webapp"
	"golang.org/x/net/websocket"
)

func TestExpiredSessionCannotUseRoomOrStream(t *testing.T) {
	hub := &Hub{clients: make(map[int64][]*Client)}
	client := voiceTestClient(-99090, 42, false)
	data := &tgwebapp.WebAppInitData{AuthDate: time.Now().Unix()}
	client.SetUser(42, data, false)
	if _, accepted := hub.claimSession(client, false); !accepted {
		t.Fatal("fresh session was rejected")
	}
	finish, status := hub.beginStream(client.RoomID, client.streamToken)
	if status != 0 {
		t.Fatalf("fresh stream status = %d", status)
	}
	finish()
	client.SetUser(42, &tgwebapp.WebAppInitData{AuthDate: time.Now().Add(-3*time.Hour - time.Second).Unix()}, false)
	if _, status := hub.beginStream(client.RoomID, client.streamToken); status != http.StatusUnauthorized {
		t.Fatalf("expired stream status = %d", status)
	}
	handleClientMessage(nil, client, ClientMessage{Type: "ping"})
	if len(client.outbox) != 0 {
		t.Fatal("expired session received a heartbeat response")
	}
}

func TestSessionExpiryNoticeArrivesBeforeSocketClose(t *testing.T) {
	hub := &Hub{clients: make(map[int64][]*Client)}
	ready := make(chan string, 1)
	finished := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(finished)
		defer ws.Close()
		client := &Client{Conn: ws, RoomID: -99091, UserID: 42}
		client.startWriter()
		defer close(client.shutdown)
		client.SetUser(42, &tgwebapp.WebAppInitData{AuthDate: time.Now().Add(-3*time.Hour + 2*time.Second).Unix()}, false)
		if _, accepted := hub.claimSession(client, false); !accepted {
			t.Error("session was rejected before expiry")
		}
		ready <- client.streamToken
		var message string
		_ = websocket.Message.Receive(ws, &message)
		hub.Unregister(nil, client)
	}))
	defer server.Close()
	conn, err := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http"), "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	token := <-ready
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var raw string
	if err := websocket.Message.Receive(conn, &raw); err != nil {
		t.Fatalf("socket closed before expiry notice: %v", err)
	}
	var event struct{ Event, Command, Code string }
	if err := json.Unmarshal([]byte(raw), &event); err != nil || event.Event != "error" || event.Command != "join" || event.Code != "session_expired" {
		t.Fatalf("incorrect expiry notice: %q", raw)
	}
	if err := websocket.Message.Receive(conn, &raw); err == nil {
		t.Fatal("socket stayed open after expiry notice")
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("expired connection was not cleaned up")
	}
	if _, status := hub.beginStream(-99091, token); status != http.StatusUnauthorized || len(hub.GetListeners(-99091)) != 0 {
		t.Fatal("expired listener or stream token remained registered")
	}
}

func TestSessionClaimsRequireExplicitSwitch(t *testing.T) {
	hub := &Hub{clients: make(map[int64][]*Client)}
	current := voiceTestClient(-99010, 10, false)
	if _, accepted := hub.claimSession(current, false); !accepted {
		t.Fatal("first session was not accepted")
	}
	otherUser := voiceTestClient(-99010, 20, false)
	if _, accepted := hub.claimSession(otherUser, false); !accepted {
		t.Fatal("another user's session was blocked")
	}
	var waiting *Client
	for i := range 8 {
		waiting = voiceTestClient(-99010-int64(i%2), 10, false)
		if _, accepted := hub.claimSession(waiting, false); accepted || waiting.sessionActive {
			t.Fatal("an additional tab stole the current session")
		}
	}
	replaced, accepted := hub.claimSession(waiting, true)
	if !accepted || len(replaced) != 1 || replaced[0] != current || !waiting.sessionActive || !current.sessionEnded {
		t.Fatal("explicit switch did not replace the previous session")
	}
	if hub.Unregister(nil, current) {
		t.Fatal("late old-session cleanup altered active membership")
	}
	if _, accepted := hub.claimSession(current, true); accepted {
		t.Fatal("a displaced connection reclaimed membership")
	}
	if replaced, accepted := hub.claimSession(waiting, false); !accepted || len(replaced) != 0 {
		t.Fatal("repeated join was not idempotent")
	}
	if !otherUser.sessionActive || len(hub.GetListeners(waiting.RoomID)) != 1 {
		t.Fatal("switch affected unrelated users or duplicated presence")
	}
}

func TestConcurrentSessionClaimsHaveOneOwner(t *testing.T) {
	for _, takeOver := range []bool{false, true} {
		hub := &Hub{clients: make(map[int64][]*Client)}
		clients := make([]*Client, 32)
		var group sync.WaitGroup
		start := make(chan struct{})
		for i := range clients {
			clients[i] = voiceTestClient(-99020-int64(i%3), 42, false)
			group.Add(1)
			go func(client *Client) {
				defer group.Done()
				<-start
				hub.claimSession(client, takeOver)
			}(clients[i])
		}
		close(start)
		group.Wait()
		active, registered := 0, 0
		for _, client := range clients {
			if client.sessionActive {
				active++
				if client.sessionEnded {
					t.Fatal("active session was marked ended")
				}
			}
		}
		for _, roomClients := range hub.clients {
			registered += len(roomClients)
		}
		if active != 1 || registered != 1 {
			t.Fatalf("takeOver=%t left %d active and %d registered sessions", takeOver, active, registered)
		}
	}
}

func TestTakeoverRemovesAllLegacySessions(t *testing.T) {
	hub := &Hub{clients: make(map[int64][]*Client)}
	for i := range 4 {
		client := voiceTestClient(-99030-int64(i%2), 42, false)
		client.sessionActive = true
		hub.clients[client.RoomID] = append(hub.clients[client.RoomID], client)
	}
	current := voiceTestClient(-99030, 42, false)
	replaced, accepted := hub.claimSession(current, true)
	if !accepted || len(replaced) != 4 || len(hub.clients) != 1 || len(hub.clients[current.RoomID]) != 1 {
		t.Fatal("takeover left old sessions registered")
	}
	for _, client := range replaced {
		if client.sessionActive || !client.sessionEnded {
			t.Fatal("an old session can still send room commands")
		}
	}
}

func TestWaitingSessionsCannotSendRoomCommands(t *testing.T) {
	for _, command := range []string{"pause", "vc_join", "get_playlists"} {
		client := voiceTestClient(-99040, 42, true)
		client.CanControl, client.AllowsWriteToPM = true, true
		handleClientMessage(nil, client, ClientMessage{Type: command})
		var event struct{ Event, Code string }
		if err := json.Unmarshal([]byte(<-client.outbox), &event); err != nil {
			t.Fatal(err)
		}
		if event.Event != "error" || event.Code != "session_in_use" {
			t.Fatalf("waiting session sent %s: %+v", command, event)
		}
	}
}

func TestReplacementNoticeArrivesBeforeSocketClose(t *testing.T) {
	hub := &Hub{clients: make(map[int64][]*Client)}
	ready := make(chan *Client, 1)
	finished := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(finished)
		client := &Client{Conn: ws, RoomID: -99050, UserID: 42}
		client.startWriter()
		defer close(client.shutdown)
		hub.claimSession(client, false)
		ready <- client
		var message string
		_ = websocket.Message.Receive(ws, &message)
		hub.Unregister(nil, client)
	}))
	defer server.Close()
	conn, err := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http"), "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-ready
	replacement := voiceTestClient(-99050, 42, false)
	if !hub.Register(nil, replacement, true) {
		t.Fatal("explicit switch was rejected")
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var raw string
	if err := websocket.Message.Receive(conn, &raw); err != nil {
		t.Fatalf("socket closed before replacement notice: %v", err)
	}
	var event struct{ Event string }
	if err := json.Unmarshal([]byte(raw), &event); err != nil || event.Event != "duplicate_session" {
		t.Fatalf("replacement notice was lost: %q, %v", raw, err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("old socket stayed open")
	}
	if len(hub.GetListeners(replacement.RoomID)) != 1 || !replacement.sessionActive {
		t.Fatal("old disconnect removed the replacement session")
	}
}

func TestUnauthenticatedCommandsStayOutsideRoom(t *testing.T) {
	for _, command := range []string{"join", "pause", "vc_join", "get_playlists"} {
		client := voiceTestClient(-99001, 0, false)
		handleClientMessage(nil, client, ClientMessage{Type: command, RequestID: "request-1"})
		for _, expected := range []string{"error", "ack"} {
			select {
			case raw := <-client.outbox:
				var event struct {
					Event     string `json:"event"`
					RequestID string `json:"requestId"`
					Command   string `json:"command"`
				}
				if err := json.Unmarshal([]byte(raw), &event); err != nil {
					t.Fatal(err)
				}
				if event.Event != expected || event.RequestID != "request-1" || event.Command != command {
					t.Fatalf("%s returned uncorrelated response: %+v", command, event)
				}
			default:
				t.Fatalf("%s did not return %s", command, expected)
			}
		}
		HubInstance.mu.RLock()
		registered := len(HubInstance.clients[client.RoomID])
		HubInstance.mu.RUnlock()
		if registered != 0 || HubInstance.Unregister(nil, client) {
			t.Fatal("unauthenticated client entered room membership")
		}
		Manager.mu.RLock()
		_, roomCreated := Manager.rooms[client.RoomID]
		Manager.mu.RUnlock()
		if roomCreated {
			t.Fatal("unauthenticated disconnect created a playback room")
		}
	}
}

func TestOutboundQueueIsBounded(t *testing.T) {
	client := voiceTestClient(-99002, 1, false)
	for i := 0; i < cap(client.outbox); i++ {
		if err := client.SendMessage("event"); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.SendMessage("overflow"); err == nil {
		t.Fatal("slow consumer accepted an unbounded backlog")
	}
	close(client.done)
	if err := client.SendMessage("closed"); err == nil {
		t.Fatal("closed writer accepted an event")
	}
}

func TestSingleWriterPreservesOrderAndShutsDown(t *testing.T) {
	finished := make(chan error, 1)
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		client := &Client{Conn: ws}
		client.startWriter()
		for i := range 50 {
			if err := client.SendMessage(fmt.Sprint(i)); err != nil {
				finished <- err
				close(client.shutdown)
				return
			}
		}
		var acknowledgment string
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		err := websocket.Message.Receive(ws, &acknowledgment)
		close(client.shutdown)
		select {
		case <-client.done:
			if err == nil && client.SendMessage("after shutdown") == nil {
				err = fmt.Errorf("writer accepted a message after shutdown")
			}
		case <-time.After(5 * time.Second):
			err = fmt.Errorf("writer leaked after shutdown")
		}
		finished <- err
	}))
	defer server.Close()
	conn, err := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http"), "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for i := range 50 {
		var message string
		if err := websocket.Message.Receive(conn, &message); err != nil {
			t.Fatal(err)
		}
		if message != fmt.Sprint(i) {
			t.Fatalf("event %d arrived as %q", i, message)
		}
	}
	if err := websocket.Message.Send(conn, "received"); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestPlaybackErrorsOnlyReachWebApp(t *testing.T) {
	cache.AdminCache.Set("admins:-99080", []*td.ChatMember{{MemberId: &td.MessageSenderUser{UserId: 42}, Status: &td.ChatMemberStatusAdministrator{Rights: &td.ChatAdministratorRights{CanManageChat: true}}}})
	t.Cleanup(func() { cache.ClearAdminCache(-99080) })
	for _, tc := range []struct {
		command   string
		permitted bool
		count     int
	}{
		{"play", false, 0}, {"enqueue", false, 0}, {"skip", false, 0},
		{"stop", false, 0}, {"remove", false, 0}, {"clear_queue", false, 0},
		{"play_playlist", false, 0}, {"enqueue_playlist", false, 0},
		{"play", true, 0}, {"seek", true, 0}, {"pause", true, 0},
		{"resume", true, 0}, {"loop", true, -1}, {"autoplay", true, 0},
	} {
		t.Run(fmt.Sprintf("%s/permitted=%t", tc.command, tc.permitted), func(t *testing.T) {
			client := voiceTestClient(-99080, 42, tc.permitted)
			client.sessionActive = true
			client.AllowsWriteToPM = true
			client.CanControl, client.CanPlay = tc.permitted, tc.permitted
			// No TDLib connection: attempting to post an error to Telegram fails
			// this test. These rejected operations need only the web-app client.
			handleClientMessage(&td.Client{}, client, ClientMessage{Type: tc.command, RequestID: "error-test", Count: tc.count})
			for _, expected := range []string{"error", "ack"} {
				select {
				case raw := <-client.outbox:
					var event struct{ Event, RequestID, Command, Data string }
					if err := json.Unmarshal([]byte(raw), &event); err != nil {
						t.Fatal(err)
					}
					if event.Event != expected || event.RequestID != "error-test" || event.Command != tc.command {
						t.Fatalf("unexpected response: %+v", event)
					}
					if expected == "error" && event.Data == "" {
						t.Fatal("missing actionable web-app error")
					}
				default:
					t.Fatalf("missing %s response", expected)
				}
			}
			if len(client.outbox) != 0 {
				t.Fatal("duplicate error response")
			}
		})
	}
}
