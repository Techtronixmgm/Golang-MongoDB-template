package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type rateLimitEntry struct {
	count     int
	expiresAt time.Time
}

type RateLimiter struct {
	mu              sync.Mutex
	entries         map[string]rateLimitEntry
	limit           int
	window          time.Duration
	lastCleanup     time.Time
	cleanupInterval time.Duration
}

func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit <= 0 {
		panic("rate limiter: limit must be greater than zero")
	}

	if window <= 0 {
		panic("rate limiter: window must be greater than zero")
	}

	cleanupInterval := window / 2
	if cleanupInterval < time.Second {
		cleanupInterval = time.Second
	}

	return &RateLimiter{
		entries:         make(map[string]rateLimitEntry),
		limit:           limit,
		window:          window,
		lastCleanup:     time.Now(),
		cleanupInterval: cleanupInterval,
	}
}

func (r *RateLimiter) Middleware(
	keyFunc func(*gin.Context) string,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := keyFunc(c)

		if key == "" {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
				"error": "unable to determine rate limit key",
			})
			return
		}

		allowed, retryAfter := r.Allow(key)

		if !allowed {
			seconds := int(retryAfter.Seconds())
			if retryAfter%time.Second != 0 {
				seconds++
			}
			if seconds < 1 {
				seconds = 1
			}

			c.Header("Retry-After", strconv.Itoa(seconds))

			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": "too many requests",
			})
			return
		}

		c.Next()
	}
}

func RateLimitKeyByIP(c *gin.Context) string {
	return "ip:" + c.ClientIP()
}

func RateLimitKeyByUserID(c *gin.Context) string {
	userID := c.GetString("userID")

	if userID == "" {
		return ""
	}

	return "user:" + userID
}

func RateLimitKeyByAccount(c *gin.Context) string {
	if c.Request.Body == nil {
		return ""
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return ""
	}

	// Restore the request body for the actual login handler.
	c.Request.Body = io.NopCloser(bytes.NewBuffer(body))

	var request struct {
		Identifier string `json:"identifier"`
	}

	if err := json.Unmarshal(body, &request); err != nil {
		return ""
	}

	identifier := strings.ToLower(strings.TrimSpace(request.Identifier))

	if identifier == "" {
		return "account-fallback:" + c.ClientIP()
	}

	return "account:" + identifier
}

// Allow checks whether a key is within its rate limit.
// It returns whether the request is allowed and the retry duration.
func (r *RateLimiter) Allow(
	key string,
) (bool, time.Duration) {
	if key == "" {
		return false, 0
	}

	now := time.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	// Periodically remove expired entries.
	if now.Sub(r.lastCleanup) >= r.cleanupInterval {
		for entryKey, entry := range r.entries {
			if !now.Before(entry.expiresAt) {
				delete(r.entries, entryKey)
			}
		}

		r.lastCleanup = now
	}

	entry, exists := r.entries[key]

	if !exists || !now.Before(entry.expiresAt) {
		entry = rateLimitEntry{
			count:     0,
			expiresAt: now.Add(r.window),
		}
	}

	entry.count++

	r.entries[key] = entry

	if entry.count > r.limit {
		retryAfter := time.Until(entry.expiresAt)

		return false, retryAfter
	}

	return true, 0
}
