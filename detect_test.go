package restyoops_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

// TestDetect_TrustFault keeps an untrusted certificate from being sent again
// Repetition cannot establish trust in a certificate.
//
// TestDetect_TrustFault 确保不受信任的证书不会被重发
// 证书不会因为重复就变得可信，重复只会推迟失败的到来
func TestDetect_TrustFault(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()

	oops := restyoops.Detect(resty.New().R().Get(server.URL))
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindTLS, oops.Kind)
	require.False(t, oops.Retryable)
}

// TestDetect_SchemeFault keeps an unsupported scheme from being sent again
// TestDetect_SchemeFault 确保不支持的协议不会被重发
func TestDetect_SchemeFault(t *testing.T) {
	oops := restyoops.Detect(resty.New().R().Get("xyz://example.com"))
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindRequest, oops.Kind)
	require.False(t, oops.Retryable)
}

// TestDetect_MissingHost keeps a name that does not exist from being sent again
// TestDetect_MissingHost 确保不存在的域名不会被重发
func TestDetect_MissingHost(t *testing.T) {
	oops := restyoops.Detect(resty.New().R().Get("http://host-that-does-not-exist-8f2a.invalid"))
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindRequest, oops.Kind)
	require.False(t, oops.Retryable)
}

// TestDetect_RefusedConnection permits repeats on refused connections.
// TestDetect_RefusedConnection 会重发被拒绝的连接，因为对端可能会恢复
func TestDetect_RefusedConnection(t *testing.T) {
	oops := restyoops.Detect(resty.New().R().Get("http://127.0.0.1:1"))
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindNetwork, oops.Kind)
	require.True(t, oops.Retryable)
}

// TestDetect_Canceled stops on context cancellation.
// TestDetect_Canceled 在请求 context 取消后停止重试。
func TestDetect_Canceled(t *testing.T) {
	oops := restyoops.Detect(nil, context.Canceled)
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindCanceled, oops.Kind)
	require.False(t, oops.Retryable)
}

// TestDetective_DetectStopsAtEndedContext stops once the request context has ended, despite rules and checks that permit repeats.
// TestDetective_DetectStopsAtEndedContext 请求 context 结束后一律停止，规则和检查都不能让它继续
func TestDetective_DetectStopsAtEndedContext(t *testing.T) {
	detective, err := restyoops.NewDetective(
		restyoops.WithKind(restyoops.KindCanceled, restyoops.Again()),
		restyoops.WithCheck(func(*resty.Response, error) *restyoops.Oops {
			return restyoops.NewOops(restyoops.KindBusiness, nil, restyoops.Again())
		}),
	)
	require.NoError(t, err)

	t.Run("case-1", func(t *testing.T) {
		// Cancellation as the cause
		// 原因本身就是取消
		oops := detective.Detect(nil, context.Canceled)
		require.Equal(t, restyoops.KindCanceled, oops.Kind)
		require.False(t, oops.Retryable)
		require.ErrorIs(t, oops, context.Canceled)
	})

	t.Run("case-2", func(t *testing.T) {
		// A canceled request context overrides an existing verdict
		// 请求 context 已取消，已有的结论也要让位
		ctx, stop := context.WithCancel(context.Background())
		stop()
		resp := &resty.Response{Request: resty.New().R().SetContext(ctx)}
		oops := detective.Detect(resp, restyoops.NewOops(restyoops.KindNetwork, context.DeadlineExceeded, restyoops.Again()))
		require.Equal(t, restyoops.KindCanceled, oops.Kind)
		require.False(t, oops.Retryable)
		require.ErrorIs(t, oops, context.Canceled)
	})

	t.Run("case-3", func(t *testing.T) {
		// An expired request context stops too
		// 请求 context 已过期，同样停止
		ctx, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer stop()
		resp := &resty.Response{Request: resty.New().R().SetContext(ctx)}
		oops := detective.Detect(resp, context.DeadlineExceeded)
		require.False(t, oops.Retryable)
		require.ErrorIs(t, oops, context.DeadlineExceeded)
	})
}

// TestDetective_DetectRespectsEndpointWait takes the maximum of the configured wait and the wait the endpoint states.
// TestDetective_DetectRespectsEndpointWait 配置的等待和 Retry-After 取较长的那个
func TestDetective_DetectRespectsEndpointWait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	t.Run("case-1", func(t *testing.T) {
		// The configured wait falls short, so the endpoint's wait wins
		// 配置的等待更短，按 Retry-After 来
		detective, err := restyoops.NewDetective(restyoops.WithStatus(http.StatusTooManyRequests, restyoops.Again(time.Second)))
		require.NoError(t, err)
		oops := detective.Detect(resty.New().R().Get(server.URL))
		require.Equal(t, 2*time.Minute, oops.WaitTime)
	})

	t.Run("case-2", func(t *testing.T) {
		// The configured wait exceeds it, so the configured wait stays
		// 配置的等待更长，保留配置的
		detective, err := restyoops.NewDetective(restyoops.WithStatus(http.StatusTooManyRequests, restyoops.Again(3*time.Minute)))
		require.NoError(t, err)
		oops := detective.Detect(resty.New().R().Get(server.URL))
		require.Equal(t, 3*time.Minute, oops.WaitTime)
	})
}

// TestDetect_DeadlineExceeded sends a timeout again, since time running out often clears up
// TestDetect_DeadlineExceeded 会重发超时，因为时间用完这种情况常常会好转
func TestDetect_DeadlineExceeded(t *testing.T) {
	oops := restyoops.Detect(nil, context.DeadlineExceeded)
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindNetwork, oops.Kind)
	require.True(t, oops.Retryable)
}

// TestDetect_UnknownCause gives up on a shape it cannot recognize
// TestDetect_UnknownCause 对认不出的形态选择放弃
func TestDetect_UnknownCause(t *testing.T) {
	oops := restyoops.Detect(nil, errors.New("unrecognized fault"))
	require.NotNil(t, oops)
	require.Equal(t, restyoops.KindUnknown, oops.Kind)
	require.False(t, oops.Retryable)
}

// TestDetect_StatusKinds checks status-based classifications.
// TestDetect_StatusKinds 检查每个状态码都落在与其补救方式相符的分类上
func TestDetect_StatusKinds(t *testing.T) {
	// The test endpoint answers with the status code that the request URL names
	// 服务端按查询参数里给的状态码应答
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statusCode, err := strconv.Atoi(r.URL.Query().Get("status"))
		// assert in place of require: this function runs outside the test goroutine
		// 处理函数不在测试 goroutine 里，用 assert 而不是 require
		assert.NoError(t, err)
		w.WriteHeader(statusCode)
	}))
	defer server.Close()

	t.Run("case-1", func(t *testing.T) {
		// Success is no fault
		// 成功不是故障
		require.Nil(t, restyoops.Detect(resty.New().R().SetQueryParam("status", "200").Get(server.URL)))
	})

	t.Run("case-2", func(t *testing.T) {
		// A redirect status below 400 is no fault
		// 400 以下的重定向状态不算故障
		require.Nil(t, restyoops.Detect(resty.New().R().SetQueryParam("status", "304").Get(server.URL)))
	})

	t.Run("case-3", func(t *testing.T) {
		// A malformed request stays malformed
		// 请求本身不对，重发还是不对
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "400").Get(server.URL))
		require.Equal(t, restyoops.KindClient, oops.Kind)
		require.Equal(t, http.StatusBadRequest, oops.StatusCode)
		require.False(t, oops.Retryable)
	})

	t.Run("case-4", func(t *testing.T) {
		// Missing credentials remain missing
		// 没有凭据，重发也没有
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "401").Get(server.URL))
		require.Equal(t, restyoops.KindClient, oops.Kind)
		require.Equal(t, http.StatusUnauthorized, oops.StatusCode)
		require.False(t, oops.Retryable)
	})

	t.Run("case-5", func(t *testing.T) {
		// A missing resource does not show up on a repeat
		// 资源不在，重发也不会出现
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "404").Get(server.URL))
		require.Equal(t, restyoops.KindClient, oops.Kind)
		require.Equal(t, http.StatusNotFound, oops.StatusCode)
		require.False(t, oops.Retryable)
	})

	t.Run("case-6", func(t *testing.T) {
		// The endpoint timed out waiting, so a second attempt can succeed
		// 对端等待超时，再来一次即可
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "408").Get(server.URL))
		require.Equal(t, restyoops.KindClient, oops.Kind)
		require.Equal(t, http.StatusRequestTimeout, oops.StatusCode)
		require.True(t, oops.Retryable)
	})

	t.Run("case-7", func(t *testing.T) {
		// The endpoint says the request came too soon, so come back in a while
		// 对端认为请求来得太早，稍后再来
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "425").Get(server.URL))
		require.Equal(t, restyoops.KindClient, oops.Kind)
		require.Equal(t, http.StatusTooEarly, oops.StatusCode)
		require.True(t, oops.Retryable)
	})

	t.Run("case-8", func(t *testing.T) {
		// Throttled: wait, then come back
		// 限流，等够了再来
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "429").Get(server.URL))
		require.Equal(t, restyoops.KindThrottle, oops.Kind)
		require.Equal(t, http.StatusTooManyRequests, oops.StatusCode)
		require.True(t, oops.Retryable)
	})

	t.Run("case-9", func(t *testing.T) {
		// A fault on the endpoint side can be transient
		// 服务端出错，可能是一时的
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "500").Get(server.URL))
		require.Equal(t, restyoops.KindUpstream, oops.Kind)
		require.Equal(t, http.StatusInternalServerError, oops.StatusCode)
		require.True(t, oops.Retryable)
	})

	t.Run("case-10", func(t *testing.T) {
		// The endpoint has not implemented it, so repeats are useless
		// 对端根本没实现，重发无用
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "501").Get(server.URL))
		require.Equal(t, restyoops.KindUpstream, oops.Kind)
		require.Equal(t, http.StatusNotImplemented, oops.StatusCode)
		require.False(t, oops.Retryable)
	})

	t.Run("case-11", func(t *testing.T) {
		// Status 502 tends to mean a transient fault
		// 网关故障，通常是一时的
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "502").Get(server.URL))
		require.Equal(t, restyoops.KindUpstream, oops.Kind)
		require.Equal(t, http.StatusBadGateway, oops.StatusCode)
		require.True(t, oops.Retryable)
	})

	t.Run("case-12", func(t *testing.T) {
		// An unavailable service tends to come back
		// 服务不可用，通常是一时的
		oops := restyoops.Detect(resty.New().R().SetQueryParam("status", "503").Get(server.URL))
		require.Equal(t, restyoops.KindUpstream, oops.Kind)
		require.Equal(t, http.StatusServiceUnavailable, oops.StatusCode)
		require.True(t, oops.Retryable)
	})
}

// TestDetect_ExplicitWait preserves the endpoint's stated wait.
// TestDetect_ExplicitWait 采用对端明确说明的等待时长。
func TestDetect_ExplicitWait(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	oops := restyoops.Detect(resty.New().R().Get(server.URL))
	require.NotNil(t, oops)
	waitTime, stated := restyoops.WaitTimeOf(oops)
	require.True(t, stated)
	require.Equal(t, 120*time.Second, waitTime)
}

// TestDetect_KeepsVerdict reuses an existing classification.
//
// TestDetect_KeepsVerdict 沿用交给它的结论，而不是再造一个
// 这让 Detect 能放在流程的任何位置，而不必担心同一个故障被分类两次
func TestDetect_KeepsVerdict(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	first := restyoops.Detect(resty.New().R().Get(server.URL))
	require.NotNil(t, first)

	again := restyoops.Detect(nil, first)
	require.Same(t, first, again)
}
