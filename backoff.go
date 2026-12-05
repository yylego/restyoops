package restyoops

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Growth returns the wait following the given count of consecutive failures, counting from 1.
// Backoff holds the result to its ceiling, so a Growth can grow without bound; it must not wrap past the int64 range.
// Doubling, Incrementing and Constant handle the common shapes; a custom function handles the rest.
//
// Growth 给出连续失败若干次之后的等待时长，失败次数从 1 开始数
// Backoff 会把结果卡在上限之内，所以 Growth 可以一直往上涨，只是不能溢出变成负数
// Doubling、Incrementing、Constant 覆盖常见的几种涨法，其它涨法传自定义函数
type Growth func(failures int) time.Duration

// Doubling waits the base on the first failure and doubles it on each extra one, saturating at the int64 maximum.
// Doubling 第 1 次失败等基础时长，每多失败一次翻一倍，到 int64 能表示的最大值就停；业内叫指数退避
func Doubling(waitTime time.Duration) Growth {
	return func(failures int) time.Duration {
		result := waitTime
		for i := 1; i < failures && result > 0; i++ {
			if result > math.MaxInt64/2 {
				return math.MaxInt64
			}
			result *= 2
		}
		return result
	}
}

// Incrementing waits the base on the first failure and adds the base on each extra one, saturating at the int64 maximum.
// A non-positive base gives zero, since multiplying a negative base can wrap past the int64 range.
// Incrementing 第 1 次失败等基础时长，每多失败一次多等一个基础时长，到 int64 能表示的最大值就停；业内叫线性退避
// 基础时长不是正数时给 0，因为负数乘上很大的次数会溢出成正数
func Incrementing(waitTime time.Duration) Growth {
	return func(failures int) time.Duration {
		if waitTime <= 0 {
			return 0
		}
		count := time.Duration(max(failures, 1))
		if waitTime > math.MaxInt64/count {
			return math.MaxInt64
		}
		return waitTime * count
	}
}

// Constant waits the same duration on each failure.
// Constant 每次失败都等同样的时长
func Constant(waitTime time.Duration) Growth {
	return func(int) time.Duration {
		return waitTime
	}
}

// Backoff computes waits in business-owned loops: the Growth decides how the wait rises with failures,
// a random spread is added, and the result stays within the ceiling.
// Resty's built-in loop has its own backoff, set through WithWaitTime; Backoff serves loops that use Detect.
// A Backoff keeps no state between calls, so goroutines can share one as long as its Growth is stateless too;
// Doubling, Incrementing and Constant are.
//
// Backoff 给业务自己的重试循环算等待时长：等待怎么随失败次数上涨由 Growth 决定，再加一段随机抖动，结果永远不超过上限
// Resty 内置的重试循环自带退避，用 WithWaitTime 设置；Backoff 服务于使用 Detect 的业务循环
// Backoff 在两次调用之间不保存状态，只要它的 Growth 也不保存状态，多个协程就可以共用一个；Doubling、Incrementing、Constant 都不保存状态
type Backoff struct {
	growth      Growth
	maxWaitTime time.Duration
	spread      time.Duration
}

// NewBackoff builds a Backoff from the Growth, the ceiling and the random spread.
// It rejects a missing Growth, negatives, and a spread above the ceiling.
//
// NewBackoff 用 Growth、上限和抖动幅度构造 Backoff
// 没给 Growth、出现负数、抖动幅度大于上限时返回错误
func NewBackoff(growth Growth, maxWaitTime, spread time.Duration) (*Backoff, error) {
	if growth == nil {
		return nil, errors.New("restyoops: growth must be given")
	}
	if maxWaitTime < 0 {
		return nil, fmt.Errorf("restyoops: maxWaitTime must be >= 0, got %s", maxWaitTime)
	}
	if spread < 0 {
		return nil, fmt.Errorf("restyoops: spread must be >= 0, got %s", spread)
	}
	if spread > maxWaitTime {
		return nil, fmt.Errorf("restyoops: spread must be <= maxWaitTime (%s), got %s", maxWaitTime, spread)
	}
	return &Backoff{
		growth:      growth,
		maxWaitTime: maxWaitTime,
		spread:      spread,
	}, nil
}

// ComputeWaitTime returns the wait following a run of consecutive failures: the Growth result, then a random amount up to the spread.
// The result stays within the ceiling: the Growth part halts at ceiling minus spread, so the random part fits beneath it.
// A negative Growth result counts as zero.
//
// ComputeWaitTime 返回连续失败若干次之后该等多久：先取 Growth 的结果，再加上不超过抖动幅度的随机时长
// 结果永远不超过上限：Growth 的部分到"上限减抖动幅度"就停，随机时长加上去也落在上限之内
// Growth 给出负数时按 0 算
func (b *Backoff) ComputeWaitTime(failures int) time.Duration {
	waitTime := min(max(b.growth(failures), 0), b.maxWaitTime-b.spread)
	if b.spread > 0 {
		waitTime += rand.N(b.spread + 1)
	}
	return waitTime
}

// ResolveWaitTime returns the wait following a fault. A wait the endpoint states, as in `Retry-After`,
// wins and is capped at the ceiling; absent a stated wait, including the case of no oops, ComputeWaitTime applies.
//
// ResolveWaitTime 返回这次故障之后该等多久：对端明确给了等待（如 Retry-After）就用它，卡在上限之内；
// 没给、或者 oops 为空时，按 ComputeWaitTime 计算
func (b *Backoff) ResolveWaitTime(oops *Oops, failures int) time.Duration {
	if waitTime, ok := WaitTimeOf(oops); ok {
		return min(waitTime, b.maxWaitTime)
	}
	return b.ComputeWaitTime(failures)
}
