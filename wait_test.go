package restyoops

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestParseWaitDuration checks seconds, dates and invalid values.
//
// TestParseWaitDuration 覆盖该头的两种写法，以及应当忽略的内容
// 对端说明该停多久是唯一权威的答案，因此两个方向读错都有害：
// 读短了会继续猛敲对端，读长了会让调用方空等
func TestParseWaitDuration(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)

	t.Run("case-1", func(t *testing.T) {
		// Seconds form
		// 秒数写法
		waitTime, stated := parseWaitDuration("120", now)
		require.True(t, stated)
		require.Equal(t, 2*time.Minute, waitTime)
	})

	t.Run("case-2", func(t *testing.T) {
		// Zero seconds: come back at once
		// 秒数写法，允许立刻再来
		waitTime, stated := parseWaitDuration("0", now)
		require.True(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-3", func(t *testing.T) {
		// Surrounding spaces are ignored
		// 两侧空白应当忽略
		waitTime, stated := parseWaitDuration(" 45 ", now)
		require.True(t, stated)
		require.Equal(t, 45*time.Second, waitTime)
	})

	t.Run("case-4", func(t *testing.T) {
		// HTTP-date form
		// 时刻写法
		waitTime, stated := parseWaitDuration("Wed, 19 Aug 2026 12:02:00 GMT", now)
		require.True(t, stated)
		require.Equal(t, 2*time.Minute, waitTime)
	})

	t.Run("case-5", func(t *testing.T) {
		// A past moment means come back at once
		// 已经过去的时刻，表示可以立刻再来
		waitTime, stated := parseWaitDuration("Wed, 19 Aug 2026 11:58:00 GMT", now)
		require.True(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-6", func(t *testing.T) {
		// No value: backoff decides
		// 没有该头，决定权交还退避
		waitTime, stated := parseWaitDuration("", now)
		require.False(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-7", func(t *testing.T) {
		// The value fits no known form, so no guess is made
		// 两种写法都不符合，不猜
		waitTime, stated := parseWaitDuration("soon", now)
		require.False(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-8", func(t *testing.T) {
		// Negative seconds mean nothing
		// 负秒数没有意义，不采信
		waitTime, stated := parseWaitDuration("-5", now)
		require.False(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})
}
