// Package realtime delivers feed events to connected users over WebSocket.
//
// Delivery is targeted, not broadcast: every event is published to a Redis
// Pub/Sub channel named after the recipient, "sn:ws:{userID}". That channel
// name is the routing key — only the user it names receives the message. An
// application instance subscribes to the whole namespace and forwards a
// message only to the local connections of that user; instances that hold no
// connection for the recipient drop it.
//
// Using Redis Pub/Sub (instead of an in-process hub alone) means several
// application instances can serve WebSockets: a post fan-out that happens on
// instance A still reaches a subscriber connected to instance B.
package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/redis/go-redis/v9"
)

// PostEvent is the message of the /post/feed/posted channel, shaped after
// homework/asyncapi.json.
type PostEvent struct {
	PostID       int64  `json:"postId"`
	PostText     string `json:"postText"`
	AuthorUserID int64  `json:"author_user_id"`
}

type client struct {
	conn   *websocket.Conn
	userID int64
	send   chan []byte
}

// Hub owns the WebSocket connections of one application instance and the
// Redis subscription that feeds them.
type Hub struct {
	rdb    *redis.Client
	prefix string
	log    *log.Logger

	mu    sync.RWMutex
	conns map[int64]map[*client]struct{}

	connected  atomic.Int64
	delivered  atomic.Uint64
	dropped    atomic.Uint64
	publishErr atomic.Uint64
}

const (
	sendBuffer   = 64
	writeTimeout = 5 * time.Second
)

// NewHub subscribes to the event namespace and starts the dispatcher.
func NewHub(ctx context.Context, rdb *redis.Client, prefix string) (*Hub, error) {
	if prefix == "" {
		prefix = "sn"
	}
	h := &Hub{
		rdb:    rdb,
		prefix: prefix,
		log:    log.Default(),
		conns:  make(map[int64]map[*client]struct{}),
	}

	sub := rdb.PSubscribe(ctx, h.channelPattern())
	if _, err := sub.Receive(ctx); err != nil {
		_ = sub.Close()
		return nil, fmt.Errorf("subscribe to %s: %w", h.channelPattern(), err)
	}
	go h.consume(ctx, sub)
	return h, nil
}

func (h *Hub) channelPattern() string { return h.prefix + ":ws:*" }
func (h *Hub) channel(uid int64) string {
	return h.prefix + ":ws:" + strconv.FormatInt(uid, 10)
}

// PublishPost sends one post event to exactly the given users. A user with no
// connection simply gets nothing; the message is not queued.
func (h *Hub) PublishPost(ctx context.Context, userIDs []int64, ev PostEvent) error {
	if len(userIDs) == 0 {
		return nil
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal post event: %w", err)
	}

	pipe := h.rdb.Pipeline()
	for _, uid := range userIDs {
		pipe.Publish(ctx, h.channel(uid), raw)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		h.publishErr.Add(1)
		return fmt.Errorf("publish post event: %w", err)
	}
	return nil
}

func (h *Hub) consume(ctx context.Context, sub *redis.PubSub) {
	defer func() { _ = sub.Close() }()
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			uid, ok := h.parseUser(msg.Channel)
			if !ok {
				continue
			}
			h.deliver(uid, []byte(msg.Payload))
		}
	}
}

func (h *Hub) parseUser(channel string) (int64, bool) {
	raw, found := strings.CutPrefix(channel, h.prefix+":ws:")
	if !found {
		return 0, false
	}
	uid, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false
	}
	return uid, true
}

// deliver hands a message to the local connections of one user. A slow client
// is skipped rather than blocking the dispatcher: the feed itself stays
// correct, the WebSocket event is best effort.
func (h *Hub) deliver(uid int64, payload []byte) {
	h.mu.RLock()
	conns := h.conns[uid]
	h.mu.RUnlock()
	if len(conns) == 0 {
		return
	}
	for c := range conns {
		select {
		case c.send <- payload:
			h.delivered.Add(1)
		default:
			h.dropped.Add(1)
		}
	}
}

func (h *Hub) add(c *client) {
	h.mu.Lock()
	if h.conns[c.userID] == nil {
		h.conns[c.userID] = make(map[*client]struct{})
	}
	h.conns[c.userID][c] = struct{}{}
	h.mu.Unlock()
	h.connected.Add(1)
}

func (h *Hub) remove(c *client) {
	h.mu.Lock()
	if set, ok := h.conns[c.userID]; ok {
		delete(set, c)
		if len(set) == 0 {
			delete(h.conns, c.userID)
		}
	}
	h.mu.Unlock()
	h.connected.Add(-1)
}

// Serve upgrades the request and streams events for userID until the client
// disconnects.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, userID int64) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The homework client is not a browser page served by this app, and
		// k6/curl send no Origin; accept any origin for the demo.
		InsecureSkipVerify: true,
	})
	if err != nil {
		h.log.Printf("ws: accept user %d: %v", userID, err)
		return
	}
	defer conn.CloseNow()

	c := &client{conn: conn, userID: userID, send: make(chan []byte, sendBuffer)}
	h.add(c)
	defer h.remove(c)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	go c.writeLoop(ctx)

	// Read loop: the client is not expected to send anything, but reading is
	// how the library notices a disconnect and answers protocol pings.
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
	}
}

func (c *client) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-c.send:
			wctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := c.conn.Write(wctx, websocket.MessageText, msg)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// Stats reports delivery counters for the demo endpoint.
type Stats struct {
	Connected   int64  `json:"connected"`
	Delivered   uint64 `json:"events_delivered"`
	Dropped     uint64 `json:"events_dropped"`
	PublishFail uint64 `json:"publish_failed"`
}

func (h *Hub) Stats() Stats {
	return Stats{
		Connected:   h.connected.Load(),
		Delivered:   h.delivered.Load(),
		Dropped:     h.dropped.Load(),
		PublishFail: h.publishErr.Load(),
	}
}

// Connections counts local connections of one user (diagnostics and tests).
func (h *Hub) Connections(userID int64) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.conns[userID])
}
