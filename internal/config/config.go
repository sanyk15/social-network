package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr             string
	DatabaseURL          string
	DatabaseReplicaURLs  []string
	TokenTTL             time.Duration
	DBMaxConns           int32
	LogRequests          bool
	ReadFallbackToMaster bool
	EnableTestAPI        bool

	RedisURL        string
	FeedSize        int
	FeedCacheTTL    time.Duration
	FriendsCacheTTL time.Duration
	PostCacheTTL    time.Duration
	FeedIncludeOwn  bool
	FeedFanoutMode  string
	FeedWorkers     int

	// Dialogs (ДЗ-5): sharded storage.
	DialogShardURLs     []string      // DIALOG_SHARD_URLS, comma-separated
	DialogControlURL    string        // DIALOG_CONTROL_URL, defaults to DATABASE_URL
	DialogVirtualShards int           // DIALOG_VIRTUAL_SHARDS, default 1024
	DialogShardRefresh  time.Duration // DIALOG_SHARD_REFRESH, default 3s
	DialogNodeID        int64         // DIALOG_NODE_ID, app instance id inside message ids
	DialogMaxText       int           // DIALOG_MAX_TEXT, default 4096
}

func Load() Config {
	return Config{
		HTTPAddr:             getenv("HTTP_ADDR", ":8080"),
		DatabaseURL:          getenv("DATABASE_URL", "postgres://social:social@localhost:5432/social?sslmode=disable"),
		DatabaseReplicaURLs:  splitURLs(getenv("DATABASE_REPLICA_URLS", "")),
		TokenTTL:             24 * time.Hour,
		DBMaxConns:           int32(getenvInt("DB_MAX_CONNS", 16)),
		LogRequests:          getenvBool("LOG_REQUESTS", true),
		ReadFallbackToMaster: getenvBool("READ_FALLBACK_TO_MASTER", true),
		EnableTestAPI:        getenvBool("ENABLE_TEST_API", false),

		RedisURL:        getenv("REDIS_URL", "redis://localhost:6379/0"),
		FeedSize:        getenvInt("FEED_SIZE", 1000),
		FeedCacheTTL:    getenvDuration("FEED_CACHE_TTL", 10*time.Minute),
		FriendsCacheTTL: getenvDuration("FRIENDS_CACHE_TTL", 10*time.Minute),
		PostCacheTTL:    getenvDuration("POST_CACHE_TTL", time.Hour),
		FeedIncludeOwn:  getenvBool("FEED_INCLUDE_OWN", true),
		FeedFanoutMode:  getenv("FEED_FANOUT_MODE", "queue"),
		FeedWorkers:     getenvInt("FEED_WORKERS", 2),

		DialogShardURLs:     splitURLs(getenv("DIALOG_SHARD_URLS", "")),
		DialogControlURL:    getenv("DIALOG_CONTROL_URL", getenv("DATABASE_URL", "postgres://social:social@localhost:5432/social?sslmode=disable")),
		DialogVirtualShards: getenvInt("DIALOG_VIRTUAL_SHARDS", 1024),
		DialogShardRefresh:  getenvDuration("DIALOG_SHARD_REFRESH", 3*time.Second),
		DialogNodeID:        int64(getenvInt("DIALOG_NODE_ID", 0)),
		DialogMaxText:       getenvInt("DIALOG_MAX_TEXT", 4096),
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getenvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func getenvBool(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func getenvDuration(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

// splitURLs parses a comma-separated list of DSNs, dropping empty entries.
func splitURLs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	urls := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			urls = append(urls, p)
		}
	}
	return urls
}
