package clickhousestore

import "context"

// Count is the number of copied spans (tests).
func (k SpanSink) Count(ctx context.Context) (int64, error) {
	var n uint64
	err := k.s.conn.QueryRow(ctx, `SELECT count() FROM `+k.qualified()).Scan(&n)
	return int64(n), err
}
