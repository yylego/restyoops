package restyoops_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

// TestAbort stops repeats and states no wait.
// TestAbort 拒绝重试，也不给等待时长
func TestAbort(t *testing.T) {
	oops := restyoops.NewOops(restyoops.KindBlock, errors.New("captcha page served"), restyoops.Abort())
	require.False(t, oops.Retryable)
	waitTime, stated := restyoops.WaitTimeOf(oops)
	require.False(t, stated)
	require.Equal(t, time.Duration(0), waitTime)
}

// TestWaitTimeOf separates a stated wait, a stated zero and an unset wait.
// TestWaitTimeOf 区分明确给出的等待、明确给出的 0 和没给的等待
func TestWaitTimeOf(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A stated wait
		// 明确给出的等待
		waitTime, stated := restyoops.WaitTimeOf(restyoops.NewOops(restyoops.KindThrottle, nil, restyoops.Again(30*time.Second)))
		require.True(t, stated)
		require.Equal(t, 30*time.Second, waitTime)
	})

	t.Run("case-2", func(t *testing.T) {
		// A stated zero: come back at once
		// 明确给出 0：可以立刻再来
		waitTime, stated := restyoops.WaitTimeOf(restyoops.NewOops(restyoops.KindThrottle, nil, restyoops.Again(0)))
		require.True(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-3", func(t *testing.T) {
		// No duration leaves the wait to backoff
		// 没给时长，交给退避
		waitTime, stated := restyoops.WaitTimeOf(restyoops.NewOops(restyoops.KindUpstream, nil, restyoops.Again()))
		require.False(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-4", func(t *testing.T) {
		// No fault, so no wait
		// 没有故障，也就没有等待
		waitTime, stated := restyoops.WaitTimeOf(nil)
		require.False(t, stated)
		require.Equal(t, time.Duration(0), waitTime)
	})
}
