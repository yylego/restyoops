package restyoops_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

func TestNewBackoff(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A ceiling below the base cannot hold a valid wait
		// 上限比基础时长还小，没有能用的等待时长
		backoff, err := restyoops.NewBackoff(10*time.Second, time.Second, 0)
		require.Nil(t, backoff)
		require.EqualError(t, err, "restyoops: maxWaitTime must be >= waitTime (10s), got 1s")
	})

	t.Run("case-2", func(t *testing.T) {
		// A spread above the ceiling would break the ceiling contract
		// 抖动幅度比上限还大，结果就可能越过上限
		backoff, err := restyoops.NewBackoff(time.Second, 10*time.Second, time.Minute)
		require.Nil(t, backoff)
		require.EqualError(t, err, "restyoops: spread must be <= maxWaitTime (10s), got 1m0s")
	})
}

func TestBackoff_ComputeWaitTime(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// Without spread: the base on the first failure, then doubling, then the ceiling
		// 不带抖动：第 1 次失败等基础时长，再往后翻倍，到上限为止
		backoff, err := restyoops.NewBackoff(10*time.Second, 30*time.Minute, 0)
		require.NoError(t, err)

		require.Equal(t, 10*time.Second, backoff.ComputeWaitTime(1))
		require.Equal(t, 20*time.Second, backoff.ComputeWaitTime(2))
		require.Equal(t, 40*time.Second, backoff.ComputeWaitTime(3))
		require.Equal(t, 1280*time.Second, backoff.ComputeWaitTime(8))
		require.Equal(t, 30*time.Minute, backoff.ComputeWaitTime(9))
		// A huge failure count gives the ceiling and causes no overflow
		// 连续失败很多次，直接给上限，不会溢出
		require.Equal(t, 30*time.Minute, backoff.ComputeWaitTime(1_000_000))
	})

	t.Run("case-2", func(t *testing.T) {
		// With spread the result stays within the ceiling, even at the ceiling itself
		// 带抖动时结果也落在上限之内，到了上限那一档同样如此
		backoff, err := restyoops.NewBackoff(10*time.Second, 30*time.Minute, 10*time.Second)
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
	backoff, err := restyoops.NewBackoff(10*time.Second, 30*time.Minute, 0)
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
		// No stated wait, so the doubling wait applies
		// 对端没给等待，按翻倍退避
		oops := restyoops.NewOops(restyoops.KindUpstream, errors.New("upstream down"), restyoops.Again())
		require.Equal(t, 40*time.Second, backoff.ResolveWaitTime(oops, 3))
	})
}
