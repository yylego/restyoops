package restyoops_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

// TestKind_String prints a kind as its own name.
// TestKind_String 检查分类按自身名称打印。
func TestKind_String(t *testing.T) {
	require.Equal(t, "THROTTLE", restyoops.KindThrottle.String())
	require.Equal(t, "kind=UPSTREAM", fmt.Sprintf("kind=%s", restyoops.KindUpstream))
}

// TestOops_ErrorInterface checks error assignment and errors.As.
//
// TestOops_ErrorInterface 验证 error 接口赋值和 errors.As。
// Oops 自身就是 error，调用方一个 "err != nil" 就能接住，也能走普通的错误链路
func TestOops_ErrorInterface(t *testing.T) {
	var cause error = restyoops.NewOops(restyoops.KindBlock, errors.New("captcha"), restyoops.Abort())
	require.Error(t, cause)

	var oops *restyoops.Oops
	require.True(t, errors.As(cause, &oops))
	require.Equal(t, restyoops.KindBlock, oops.Kind)
}

// TestOops_UnwrapReachesCause checks errors.Is and errors.Unwrap.
// TestOops_UnwrapReachesCause 让 errors.Is 能看穿到真正出问题的那一层
func TestOops_UnwrapReachesCause(t *testing.T) {
	root := errors.New("connection reset")
	oops := restyoops.NewOops(restyoops.KindNetwork, root, restyoops.Again())

	require.ErrorIs(t, oops, root)
	require.Equal(t, root, errors.Unwrap(oops))
}

// TestOops_ErrorTextLocatesIt leads with what is needed to find the request again
// TestOops_ErrorTextLocatesIt 把重新定位这个请求所需的信息放在前面
func TestOops_ErrorTextLocatesIt(t *testing.T) {
	oops := &restyoops.Oops{
		Kind:       restyoops.KindThrottle,
		StatusCode: http.StatusTooManyRequests,
		Method:     http.MethodGet,
		URL:        "https://api.example.com/items",
		Attempt:    2,
		Retryable:  true,
		WaitTime:   30 * time.Second,
		Cause:      errors.New("quota exhausted"),
	}

	require.Equal(t, "restyoops: THROTTLE GET https://api.example.com/items status=429 attempt=2 retryable wait=30s: quota exhausted", oops.Error())
}

// TestOops_ErrorTextWithoutCause includes status details without inventing a cause.
//
// TestOops_ErrorTextWithoutCause 在状态码已经说明问题时依然可读
// 没有底层原因时不编造一个占位的原因，消息里只有状态码这些真实信息
func TestOops_ErrorTextWithoutCause(t *testing.T) {
	oops := &restyoops.Oops{Kind: restyoops.KindClient, StatusCode: http.StatusNotFound}
	require.Equal(t, "restyoops: CLIENT status=404", oops.Error())
	require.Nil(t, errors.Unwrap(oops))
}

// TestNewOops_GivesUpWithoutRule stops repeats when no rule is supplied.
// Giving up is the safe default, since repeating something unexamined can do harm
//
// TestNewOops_GivesUpWithoutRule 在没有规则说明时把故障当作最终结果
// 放弃才是安全的默认值，因为重复一件没有想清楚的事情可能造成伤害
func TestNewOops_GivesUpWithoutRule(t *testing.T) {
	oops := restyoops.NewOops(restyoops.KindBusiness, errors.New("balance too low"))
	require.False(t, oops.Retryable)
}

// TestNewOops_AcceptsUnknownKind accepts custom kind values.
//
// TestNewOops_AcceptsUnknownKind 接受内置清单之外的分类
// Kind 是开放类型，调用方自己定义的分类同样能用，不会 panic
func TestNewOops_AcceptsUnknownKind(t *testing.T) {
	require.NotPanics(t, func() {
		oops := restyoops.NewOops(restyoops.Kind("CUSTOM"), errors.New("custom fault"), restyoops.Again())
		require.Equal(t, restyoops.Kind("CUSTOM"), oops.Kind)
		require.True(t, oops.Retryable)
	})
}

// TestOops_FormatsThroughErrorVerb checks formatting through the error interface.
// TestOops_FormatsThroughErrorVerb 能像任何其它 error 一样通过 error 格式化动词打印
func TestOops_FormatsThroughErrorVerb(t *testing.T) {
	oops := restyoops.NewOops(restyoops.KindUpstream, errors.New("upstream down"), restyoops.Again())
	require.Equal(t, "请求失败: restyoops: UPSTREAM retryable: upstream down", fmt.Sprintf("请求失败: %v", oops))
}
