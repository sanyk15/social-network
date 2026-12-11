package realtime

import (
	"context"
	"encoding/json"
	"testing"
)

func TestParseUser(t *testing.T) {
	h := &Hub{prefix: "sn"}
	cases := map[string]int64{
		"sn:ws:1":       1,
		"sn:ws:1000000": 1000000,
	}
	for channel, want := range cases {
		got, ok := h.parseUser(channel)
		if !ok || got != want {
			t.Errorf("parseUser(%q) = %d, %v; want %d, true", channel, got, ok, want)
		}
	}
	for _, bad := range []string{"sn:feed:1", "sn:ws:abc", "sn:ws:", "other:ws:5"} {
		if _, ok := h.parseUser(bad); ok {
			t.Errorf("parseUser(%q) should fail", bad)
		}
	}
}

func TestChannel(t *testing.T) {
	h := &Hub{prefix: "sn"}
	if got, want := h.channel(42), "sn:ws:42"; got != want {
		t.Fatalf("channel = %q, want %q", got, want)
	}
	if got, want := h.channelPattern(), "sn:ws:*"; got != want {
		t.Fatalf("pattern = %q, want %q", got, want)
	}
}

// TestPostEventShape pins the JSON field names to homework/asyncapi.json:
// postId, postText, author_user_id.
func TestPostEventShape(t *testing.T) {
	raw, err := json.Marshal(PostEvent{PostID: 7, PostText: "привет", AuthorUserID: 3})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"postId", "postText", "author_user_id"} {
		if _, ok := got[key]; !ok {
			t.Errorf("event is missing %q: %s", key, raw)
		}
	}
	if len(got) != 3 {
		t.Errorf("unexpected extra fields: %s", raw)
	}
}

// TestDeliverSkipsSlowClient checks that one slow consumer cannot block the
// dispatcher: the message is dropped and counted, not queued forever.
func TestDeliverSkipsSlowClient(t *testing.T) {
	h := &Hub{conns: make(map[int64]map[*client]struct{})}
	c := &client{userID: 1, send: make(chan []byte, 1)}
	h.add(c)

	h.deliver(1, []byte("first"))
	h.deliver(1, []byte("second"))

	if got := h.delivered.Load(); got != 1 {
		t.Errorf("delivered = %d, want 1", got)
	}
	if got := h.dropped.Load(); got != 1 {
		t.Errorf("dropped = %d, want 1", got)
	}

	h.remove(c)
	if got := h.Connections(1); got != 0 {
		t.Errorf("connections = %d after remove, want 0", got)
	}
}

// TestDeliverUnknownUserIsNoop: a message for a user with no local connection
// is dropped without touching any counter that implies delivery.
func TestDeliverUnknownUserIsNoop(t *testing.T) {
	h := &Hub{conns: make(map[int64]map[*client]struct{})}
	h.deliver(99, []byte("nobody"))
	if h.delivered.Load() != 0 || h.dropped.Load() != 0 {
		t.Fatal("delivery to an unconnected user must be a no-op")
	}
}

func TestPublishPostEmptyList(t *testing.T) {
	h := &Hub{}
	if err := h.PublishPost(context.Background(), nil, PostEvent{}); err != nil {
		t.Fatalf("empty publish: %v", err)
	}
}
