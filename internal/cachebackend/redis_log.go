package cachebackend

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/redis/go-redis/v9"
)

// The Redis client logs pool events (failed dials, rejected connections)
// through its own logger, which writes to stderr outside the structured log
// and can name the endpoint. Its messages are routed to slog instead, with
// the same rule as unavailable: an error becomes its fixed class and any
// string argument is left out, so no address, server reply or URL reaches
// the log. Numbers (attempt counts, connection IDs) are kept.
func init() {
	redis.SetLogger(redisLogger{})
}

type redisLogger struct{}

func (redisLogger) Printf(ctx context.Context, format string, args ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	slog.Default().WarnContext(ctx, "cache_client_message", "backend", "redis", "detail", redisLogDetail(format, args))
}

func redisLogDetail(format string, args []any) string {
	safe := make([]any, len(args))
	for i, arg := range args {
		switch v := arg.(type) {
		case error:
			safe[i] = causeClass(v)
		case string, fmt.Stringer, []byte:
			safe[i] = "[omitted]"
		default:
			safe[i] = v
		}
	}
	return fmt.Sprintf(format, safe...)
}
