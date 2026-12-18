package realtime

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// busMsg wraps outbound room events sent across instances via Redis Pub/Sub.
type busMsg struct {
	Kind      string          `json:"k"` // "all", "target", "hosts", "kick", "close"
	TargetID  string          `json:"t,omitempty"`
	ExcludeID string          `json:"x,omitempty"`
	Reason    string          `json:"r,omitempty"`
	Msg       OutboundMessage `json:"m,omitempty"`
}

// redisBus coordinates room broadcasts, presence, and clean locks across Vercel instances.
type redisBus struct {
	rdb  *redis.Client
	mu   sync.Mutex
	subs map[string]context.CancelFunc
}

// newRedisBus parses redisURL, verifies connectivity, and returns an active bus.
func newRedisBus(redisURL string) (*redisBus, error) {
	opts, err := redis.ParseURL(strings.TrimSpace(redisURL))
	if err != nil {
		return nil, err
	}
	rdb := redis.NewClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, err
	}
	return &redisBus{
		rdb:  rdb,
		subs: make(map[string]context.CancelFunc),
	}, nil
}

func (b *redisBus) close() {
	b.mu.Lock()
	for k, cancel := range b.subs {
		cancel()
		delete(b.subs, k)
	}
	b.mu.Unlock()
	_ = b.rdb.Close()
}

// ensureSub subscribes once to sr:room:{code} while local WebSocket clients exist for that room.
func (b *redisBus) ensureSub(code string, onMsg func(string, busMsg)) {
	b.mu.Lock()
	if _, ok := b.subs[code]; ok {
		b.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.subs[code] = cancel
	b.mu.Unlock()

	ps := b.rdb.Subscribe(ctx, "sr:room:"+code)
	go func() {
		defer func() { _ = ps.Close() }()
		ch := ps.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case m, ok := <-ch:
				if !ok {
					return
				}
				var env busMsg
				if json.Unmarshal([]byte(m.Payload), &env) == nil {
					onMsg(code, env)
				}
			}
		}
	}()
}

// stopSub tears down the Pub/Sub listener when a room has no remaining local sockets.
func (b *redisBus) stopSub(code string) {
	b.mu.Lock()
	if cancel, ok := b.subs[code]; ok {
		cancel()
		delete(b.subs, code)
	}
	b.mu.Unlock()
}

func (b *redisBus) pub(code string, env busMsg) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return b.rdb.Publish(ctx, "sr:room:"+code, string(raw)).Err()
}

// setOnline marks a participant online or removes them and records emptySince when 0 stay online.
func (b *redisBus) setOnline(code, pid string, online bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	okKey := "sr:online:" + code
	emptyKey := "sr:empty:" + code
	if online {
		_ = b.rdb.HSet(ctx, okKey, pid, strconv.FormatInt(time.Now().UTC().UnixMilli(), 10)).Err()
		_ = b.rdb.Expire(ctx, okKey, time.Hour).Err()
		_ = b.rdb.Del(ctx, emptyKey).Err()
		return
	}
	_ = b.rdb.HDel(ctx, okKey, pid).Err()
	if n, err := b.rdb.HLen(ctx, okKey).Result(); err == nil && n == 0 {
		_ = b.rdb.Set(ctx, emptyKey, strconv.FormatInt(time.Now().UTC().Unix(), 10), 24*time.Hour).Err()
	}
}

// onlineMap returns active participants seen within the last 55s and prunes stale entries.
func (b *redisBus) onlineMap(code string) map[string]bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	okKey := "sr:online:" + code
	vals, err := b.rdb.HGetAll(ctx, okKey).Result()
	out := make(map[string]bool)
	if err != nil {
		return out
	}
	cutoff := time.Now().UTC().Add(-55 * time.Second).UnixMilli()
	var stale []string
	for pid, rawMS := range vals {
		ms, err := strconv.ParseInt(rawMS, 10, 64)
		if err != nil || ms < cutoff {
			stale = append(stale, pid)
			continue
		}
		out[pid] = true
	}
	if len(stale) > 0 {
		_ = b.rdb.HDel(ctx, okKey, stale...).Err()
	}
	return out
}

func (b *redisBus) emptySince(code string) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := b.rdb.Get(ctx, "sr:empty:"+code).Result()
	if err != nil {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0).UTC(), true
}

func (b *redisBus) setShare(code, presenterID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	key := "sr:share:" + code
	if presenterID == "" {
		_ = b.rdb.Del(ctx, key).Err()
		return
	}
	_ = b.rdb.Set(ctx, key, presenterID, 3*time.Hour).Err()
}

func (b *redisBus) getShare(code string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	val, _ := b.rdb.Get(ctx, "sr:share:"+code).Result()
	return strings.TrimSpace(val)
}

func (b *redisBus) tryLock(key string, ttl time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ok, err := b.rdb.SetNX(ctx, key, "1", ttl).Result()
	return err == nil && ok
}
