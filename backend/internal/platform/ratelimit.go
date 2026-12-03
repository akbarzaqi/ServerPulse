package platform

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	rateLimitSeq      atomic.Uint64
	rateLimitInstance atomic.Uint64
)

var slidingWindowScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
local member = ARGV[4]

redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window)
local count = redis.call('ZCARD', key)
if count >= limit then
	return 0
end
redis.call('ZADD', key, now, member)
redis.call('PEXPIRE', key, window)
return 1
`)

// RateLimitMiddleware enforces a Redis-backed sliding-window rate limit per client IP.
// Each middleware instance uses an isolated key namespace so separate routes do not share buckets.
// Forwarded IP headers (X-Forwarded-For, X-Real-IP) are only honored when the immediate peer IP
// belongs to one of trustedProxies.
func RateLimitMiddleware(rdb *redis.Client, limit int, window time.Duration, trustedProxies ...netip.Prefix) func(http.Handler) http.Handler {
	instanceID := rateLimitInstance.Add(1)
	prefixes := append([]netip.Prefix(nil), trustedProxies...)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rdb == nil || limit <= 0 || window <= 0 {
				next.ServeHTTP(w, r)
				return
			}

			key := fmt.Sprintf("rl:%d:%s", instanceID, clientIP(r, prefixes))
			nowMs := time.Now().UnixMilli()
			windowMs := window.Milliseconds()
			member := fmt.Sprintf("%d-%d", nowMs, rateLimitSeq.Add(1))

			allowed, err := slidingWindowScript.Run(r.Context(), rdb, []string{key}, nowMs, windowMs, limit, member).Int()
			if err == nil && allowed == 0 {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", strconv.Itoa(max(1, int(window.Seconds()))))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func clientIP(r *http.Request, trustedProxies []netip.Prefix) string {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	peerAddr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peerAddr = peerAddr.Unmap()

	if isTrustedProxy(peerAddr, trustedProxies) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			// Walk right-to-left so prepended client spoofs cannot override the proxy-appended IP.
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				if candidate == "" {
					continue
				}
				addr, parseErr := netip.ParseAddr(candidate)
				if parseErr != nil {
					continue
				}
				addr = addr.Unmap()
				if isTrustedProxy(addr, trustedProxies) {
					continue
				}
				return addr.String()
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if addr, parseErr := netip.ParseAddr(xri); parseErr == nil {
				return addr.Unmap().String()
			}
		}
	}

	return peerAddr.String()
}

func isTrustedProxy(addr netip.Addr, trustedProxies []netip.Prefix) bool {
	for _, p := range trustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
