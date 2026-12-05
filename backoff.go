package restyoops

import (
	"fmt"
	"math/rand/v2"
	"time"
)

// Backoff computes waits in business-owned loops: each failure doubles the wait, a random spread is added,
// and the result stays within the ceiling. Resty's built-in loop has its own backoff, set through WithWaitTime;
// Backoff serves loops that use Detect.
//
// Backoff 给业务自己的重试循环算等待时长：每多失败一次翻一倍，再加一段随机抖动，结果永远不超过上限
// Resty 内置的重试循环自带退避，用 WithWaitTime 设置；Backoff 服务于使用 Detect 的业务循环
type Backoff struct {
	waitTime    time.Duration
	maxWaitTime time.Duration
	spread      time.Duration
}

// NewBackoff builds a Backoff from the base wait, the ceiling and the random spread.
// It rejects invalid values: negatives, a ceiling below the base, a spread above the ceiling.
//
// NewBackoff 用基础时长、上限和抖动幅度构造 Backoff
// 参数不合法时返回错误：出现负数、上限小于基础时长、抖动幅度大于上限
func NewBackoff(waitTime, maxWaitTime, spread time.Duration) (*Backoff, error) {
	if waitTime < 0 {
		return nil, fmt.Errorf("restyoops: waitTime must be >= 0, got %s", waitTime)
	}
	if maxWaitTime < waitTime {
		return nil, fmt.Errorf("restyoops: maxWaitTime must be >= waitTime (%s), got %s", waitTime, maxWaitTime)
	}
	if spread < 0 {
		return nil, fmt.Errorf("restyoops: spread must be >= 0, got %s", spread)
	}
	if spread > maxWaitTime {
		return nil, fmt.Errorf("restyoops: spread must be <= maxWaitTime (%s), got %s", maxWaitTime, spread)
	}
	return &Backoff{
		waitTime:    waitTime,
		maxWaitTime: maxWaitTime,
		spread:      spread,
	}, nil
}

// ComputeWaitTime returns the wait following a run of consecutive failures.
// The first failure waits the base; each extra failure doubles it; then a random amount up to the spread is added.
// The result stays within the ceiling: doubling halts at ceiling minus spread, so the random part fits beneath it.
//
// ComputeWaitTime 返回连续失败若干次之后该等多久
// 第 1 次失败等基础时长，每多失败一次翻一倍，再加上不超过抖动幅度的随机时长
// 结果永远不超过上限：翻倍的部分到"上限减抖动幅度"就停，随机时长加上去也落在上限之内
func (b *Backoff) ComputeWaitTime(failures int) time.Duration {
	limit := b.maxWaitTime - b.spread
	waitTime := min(b.waitTime, limit)
	// Doubling halts at the limit, so a huge failure count causes no overflow and no long loop.
	// 翻倍到上限就停，失败次数再大也不会溢出，也不会一直空转
	for i := 1; i < failures && 0 < waitTime && waitTime < limit; i++ {
		waitTime += min(waitTime, limit-waitTime)
	}
	if b.spread > 0 {
		waitTime += rand.N(b.spread + 1)
	}
	return waitTime
}

// ResolveWaitTime returns the wait following a fault. A wait the endpoint states, as in `Retry-After`,
// wins and is capped at the ceiling; absent a stated wait, including the case of no oops, the doubling wait from ComputeWaitTime applies.
//
// ResolveWaitTime 返回这次故障之后该等多久：对端明确给了等待（如 Retry-After）就用它，卡在上限之内；
// 没给、或者 oops 为空时，按 ComputeWaitTime 翻倍退避
func (b *Backoff) ResolveWaitTime(oops *Oops, failures int) time.Duration {
	if waitTime, ok := WaitTimeOf(oops); ok {
		return min(waitTime, b.maxWaitTime)
	}
	return b.ComputeWaitTime(failures)
}
