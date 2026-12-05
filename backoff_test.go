package restyoops_test

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

func TestDoubling(t *testing.T) {
	growth := restyoops.Doubling(10 * time.Second)
	require.Equal(t, 10*time.Second, growth(1))
	require.Equal(t, 20*time.Second, growth(2))
	require.Equal(t, 40*time.Second, growth(3))
	// A huge failure count saturates and causes no overflow
	// 失败次数很大时停在最大值，不会溢出
	require.Equal(t, time.Duration(math.MaxInt64), growth(1_000_000))
}

func TestIncrementing(t *testing.T) {
	growth := restyoops.Incrementing(time.Second)
	require.Equal(t, time.Second, growth(1))
	require.Equal(t, 2*time.Second, growth(2))
	require.Equal(t, 15*time.Second, growth(15))
	// A huge failure count saturates and causes no overflow
	// 失败次数很大时停在最大值，不会溢出
	require.Equal(t, time.Duration(math.MaxInt64), restyoops.Incrementing(time.Hour)(math.MaxInt))
	// A negative base gives zero, even with a huge failure count
	// 基础时长是负数时给 0，失败次数很大也不会溢出成正数
	require.Equal(t, time.Duration(0), restyoops.Incrementing(-time.Hour)(math.MaxInt))
}

func TestConstant(t *testing.T) {
	growth := restyoops.Constant(3 * time.Second)
	require.Equal(t, 3*time.Second, growth(1))
	require.Equal(t, 3*time.Second, growth(100))
}

func TestNewBackoff(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A Backoff needs a Growth to know how the wait rises
		// 没给 Growth，不知道等待怎么涨
		backoff, err := restyoops.NewBackoff(nil, time.Minute, 0)
		require.Nil(t, backoff)
		require.EqualError(t, err, "restyoops: growth must be given")
	})

	t.Run("case-2", func(t *testing.T) {
		// A spread above the ceiling would break the ceiling contract
		// 抖动幅度比上限还大，结果就可能越过上限
		backoff, err := restyoops.NewBackoff(restyoops.Doubling(time.Second), 10*time.Second, time.Minute)
		require.Nil(t, backoff)
		require.EqualError(t, err, "restyoops: spread must be <= maxWaitTime (10s), got 1m0s")
	})
}

func TestBackoff_ComputeWaitTime(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// Doubling without spread: up to the ceiling
		// 翻倍、不带抖动：一路翻倍，到上限为止
		backoff, err := restyoops.NewBackoff(restyoops.Doubling(10*time.Second), 30*time.Minute, 0)
		require.NoError(t, err)

		require.Equal(t, 10*time.Second, backoff.ComputeWaitTime(1))
		require.Equal(t, 20*time.Second, backoff.ComputeWaitTime(2))
		require.Equal(t, 1280*time.Second, backoff.ComputeWaitTime(8))
		require.Equal(t, 30*time.Minute, backoff.ComputeWaitTime(9))
		require.Equal(t, 30*time.Minute, backoff.ComputeWaitTime(1_000_000))
	})

	t.Run("case-2", func(t *testing.T) {
		// Incrementing up to the ceiling
		// 每次多加一个基础时长，到上限为止
		backoff, err := restyoops.NewBackoff(restyoops.Incrementing(time.Second), 15*time.Second, 0)
		require.NoError(t, err)

		require.Equal(t, time.Second, backoff.ComputeWaitTime(1))
		require.Equal(t, 3*time.Second, backoff.ComputeWaitTime(3))
		require.Equal(t, 15*time.Second, backoff.ComputeWaitTime(20))
	})

	t.Run("case-3", func(t *testing.T) {
		// A custom Growth: a fixed table of waits, the last one repeating
		// 自定义 Growth：按一张固定的表取等待时长，超出表的都按最后一档
		table := []time.Duration{time.Second, 5 * time.Second, time.Minute}
		backoff, err := restyoops.NewBackoff(func(failures int) time.Duration {
			return table[min(max(failures, 1), len(table))-1]
		}, time.Hour, 0)
		require.NoError(t, err)

		require.Equal(t, time.Second, backoff.ComputeWaitTime(1))
		require.Equal(t, 5*time.Second, backoff.ComputeWaitTime(2))
		require.Equal(t, time.Minute, backoff.ComputeWaitTime(7))
	})

	t.Run("case-4", func(t *testing.T) {
		// With spread the result stays within the ceiling, even at the ceiling itself
		// 带抖动时结果也落在上限之内，到了上限那一档同样如此
		backoff, err := restyoops.NewBackoff(restyoops.Doubling(10*time.Second), 30*time.Minute, 10*time.Second)
		require.NoError(t, err)

		for range 100 {
			waitTime := backoff.ComputeWaitTime(1)
			require.GreaterOrEqual(t, waitTime, 10*time.Second)
			require.LessOrEqual(t, waitTime, 20*time.Second)
		}
		for range 100 {
			waitTime := backoff.ComputeWaitTime(100)
			require.GreaterOrEqual(t, waitTime, 30*time.Minute-10*time.Second)
			require.LessOrEqual(t, waitTime, 30*time.Minute)
		}
	})
}

func TestBackoff_ResolveWaitTime(t *testing.T) {
	backoff, err := restyoops.NewBackoff(restyoops.Doubling(10*time.Second), 30*time.Minute, 0)
	require.NoError(t, err)

	t.Run("case-1", func(t *testing.T) {
		// The endpoint states a wait, which is used as given
		// 对端明确给了等待，照它的来
		oops := restyoops.NewOops(restyoops.KindThrottle, nil, restyoops.Again(2*time.Minute))
		require.Equal(t, 2*time.Minute, backoff.ResolveWaitTime(oops, 5))
	})

	t.Run("case-2", func(t *testing.T) {
		// A stated wait beyond the ceiling is capped at the ceiling
		// 对端给的等待超过上限，卡在上限
		oops := restyoops.NewOops(restyoops.KindThrottle, nil, restyoops.Again(24*time.Hour))
		require.Equal(t, 30*time.Minute, backoff.ResolveWaitTime(oops, 1))
	})

	t.Run("case-3", func(t *testing.T) {
		// No stated wait, so the Growth decides
		// 对端没给等待，按 Growth 算
		oops := restyoops.NewOops(restyoops.KindUpstream, errors.New("upstream down"), restyoops.Again())
		require.Equal(t, 40*time.Second, backoff.ResolveWaitTime(oops, 3))
	})
}

// A Backoff picks the wait in a business-owned loop: the Growth sets the shape, the ceiling caps it.
// Backoff 给业务自己的重试循环挑等待时长：Growth 定涨法，上限封顶
func ExampleNewBackoff() {
	doubling, err := restyoops.NewBackoff(restyoops.Doubling(10*time.Second), time.Minute, 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	incrementing, err := restyoops.NewBackoff(restyoops.Incrementing(time.Second), 3*time.Second, 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	for failures := 1; failures <= 4; failures++ {
		fmt.Println(failures, doubling.ComputeWaitTime(failures), incrementing.ComputeWaitTime(failures))
	}
	// Output:
	// 1 10s 1s
	// 2 20s 2s
	// 3 40s 3s
	// 4 1m0s 3s
}
