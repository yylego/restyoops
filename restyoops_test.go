package restyoops_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

// TestSetup_RepeatsUpstreamFault checks repeats on HTTP 500.
//
// TestSetup_RepeatsUpstreamFault 会重发 500，而 resty 自己从来不会
// 不管的话 resty 对状态码一次都不重试，于是 SetRetryCount 看着已经配好、实际毫无作用
func TestSetup_RepeatsUpstreamFault(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	// 1 first send + 3 repeats
	// 1 次首发 + 3 次重试
	require.Equal(t, int32(4), hits.Load())
}

// TestSetup_TruncatedResponse repeats a GET when the response is truncated.
// TestSetup_TruncatedResponse 检查响应体传输中断后会重试 GET。
func TestSetup_TruncatedResponse(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A GET with a repeat rule is sent again and gets the whole content
		// GET 遇到中断且规则允许重发，第二次拿到完整内容
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Content-Length", "10")
			}
			_, err := w.Write([]byte("docs"))
			assert.NoError(t, err)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
			restyoops.WithKind(restyoops.KindNetwork, restyoops.Again()),
		)
		require.NoError(t, err)
		resp, err := client.R().Get(server.URL)
		require.NoError(t, err)
		require.Equal(t, "docs", resp.String())
		require.Equal(t, int32(2), hits.Load())
	})

	t.Run("case-2", func(t *testing.T) {
		// A GET with an abort rule stops at the first truncation
		// GET 遇到中断但规则叫停，只发一次
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Content-Length", "10")
			}
			_, err := w.Write([]byte("docs"))
			assert.NoError(t, err)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
			restyoops.WithKind(restyoops.KindNetwork, restyoops.Abort()),
		)
		require.NoError(t, err)
		_, err = client.R().Get(server.URL)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Equal(t, int32(1), hits.Load())
	})

	t.Run("case-3", func(t *testing.T) {
		// A POST is not sent again, even with a repeat rule
		// POST 即使规则允许重发，也只发一次
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Content-Length", "10")
			}
			_, err := w.Write([]byte("docs"))
			assert.NoError(t, err)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
			restyoops.WithKind(restyoops.KindNetwork, restyoops.Again()),
		)
		require.NoError(t, err)
		_, err = client.R().Post(server.URL)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Equal(t, int32(1), hits.Load())
	})
}

// TestSetup_RequestBodies stops repeats with streams and preserves repeats with text.
// TestSetup_RequestBodies 验证流式请求体不重试，文本请求体仍可原样重发。
func TestSetup_RequestBodies(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A stream payload cannot be read twice, so it goes out once
		// 流式请求体读不了第二遍，只发一次
		received := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			content, err := io.ReadAll(req.Body)
			assert.NoError(t, err)
			received <- string(content)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, err := client.R().SetBody(strings.NewReader("payload")).Put(server.URL)
		require.Error(t, err)
		require.Equal(t, http.StatusInternalServerError, resp.StatusCode())

		var contents []string
		for len(received) > 0 {
			contents = append(contents, <-received)
		}
		require.Equal(t, []string{"payload"}, contents)
	})

	t.Run("case-2", func(t *testing.T) {
		// A text payload goes out the same on each attempt
		// 文本请求体每次都原样发出
		received := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			content, err := io.ReadAll(req.Body)
			assert.NoError(t, err)
			received <- string(content)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, err := client.R().SetBody("payload").Put(server.URL)
		require.Error(t, err)
		require.Equal(t, http.StatusInternalServerError, resp.StatusCode())

		var contents []string
		for len(received) > 0 {
			contents = append(contents, <-received)
		}
		require.Equal(t, []string{"payload", "payload", "payload", "payload"}, contents)
	})
}

// TestSetup_HugeEndpointWait stops instead of overflowing the stated wait.
// TestSetup_HugeEndpointWait 检查极长等待不会溢出并造成提前重试。
func TestSetup_HugeEndpointWait(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// Seconds just past the maximum duration
		// 秒数刚好超出 time.Duration 能表示的上限
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Retry-After", "9223372037")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, cause := client.R().Get(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(1), hits.Load())

		waitTime, stated := restyoops.WaitTimeOf(restyoops.Detect(resp, cause))
		require.True(t, stated)
		require.Equal(t, time.Duration(1<<63-1), waitTime)
	})

	t.Run("case-2", func(t *testing.T) {
		// Seconds past the int64 range
		// 秒数超出 int64 的范围
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Retry-After", "9223372036854775808")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, cause := client.R().Get(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(1), hits.Load())

		waitTime, stated := restyoops.WaitTimeOf(restyoops.Detect(resp, cause))
		require.True(t, stated)
		require.Equal(t, time.Duration(1<<63-1), waitTime)
	})

	t.Run("case-3", func(t *testing.T) {
		// Seconds past the uint64 range
		// 秒数超出 uint64 的范围
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Retry-After", "18446744073709551616")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, cause := client.R().Get(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(1), hits.Load())

		waitTime, stated := restyoops.WaitTimeOf(restyoops.Detect(resp, cause))
		require.True(t, stated)
		require.Equal(t, time.Duration(1<<63-1), waitTime)
	})
}

// TestSetup_StopsAtClientFault leaves a 404 alone, since the resource stays absent
// HTTP 404 does not warrant automatic repeats with default rules.
//
// TestSetup_StopsAtClientFault 不重发 404，因为资源不会因此出现
// resty 自带的 AddRetryAfterErrorCondition 会重发所有 4xx，毫无意义地反复敲对端
func TestSetup_StopsAtClientFault(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(1), hits.Load())
}

// TestSetup_KeepsNetworkRepeat proves the built-in condition does not silence transport repeats
// Configured conditions must also handle transport faults.
//
// TestSetup_KeepsNetworkRepeat 证明内置条件不会把传输层重试关掉
// resty 每轮先假定传输故障要重试，然后让任何条件去覆盖这个假定
// 它自带的检查函数在此处回答“否”，不再触发网络重试
func TestSetup_KeepsNetworkRepeat(t *testing.T) {
	var tries atomic.Int32
	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	client.AddRetryHook(func(_ *resty.Response, _ error) { tries.Add(1) })

	_, cause := client.R().Get("http://127.0.0.1:1")
	require.Error(t, cause)

	require.Greater(t, tries.Load(), int32(0))
}

// TestSetup_StopsAtTrustFault leaves an untrusted certificate alone
// Certificate trust needs correction, not repeats.
//
// TestSetup_StopsAtTrustFault 不重发不受信任的证书
// 这正是 resty 重试得最起劲的故障，因为开箱状态下所有传输故障都会重试
func TestSetup_StopsAtTrustFault(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer server.Close()

	var tries atomic.Int32
	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	client.AddRetryHook(func(_ *resty.Response, _ error) { tries.Add(1) })

	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(0), tries.Load())
}

// TestSetup_GuardsUnsafeRepeat stops POST repeats despite HTTP 500.
//
// TestSetup_GuardsUnsafeRepeat 收到 500 响应后不重发 POST，因为它可能已经生效
// 重发有下单两次的风险，而且没有任何状态码能说明它到底生效了没有
func TestSetup_GuardsUnsafeRepeat(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	_, cause := client.R().Post(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(1), hits.Load())

	var oops *restyoops.Oops
	require.True(t, errors.As(cause, &oops))
	require.False(t, oops.Retryable)
}

// TestSetup_GuardsThrottledPost requires consent to repeat a POST, including on 429.
// TestSetup_GuardsThrottledPost 即使收到 429，也需要明确允许才能重发 POST。
func TestSetup_GuardsThrottledPost(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	_, cause := client.R().Post(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(1), hits.Load())
}

// TestWithWaitTime_StopsAtLimit stops when the stated wait goes past the limit, instead of cutting it short.
// TestWithWaitTime_StopsAtLimit 对端要求的等待超出上限时停止，不把等待截短后提前请求
func TestWithWaitTime_StopsAtLimit(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, 5*time.Millisecond),
	)
	require.NoError(t, err)
	resp, cause := client.R().Get(server.URL)
	require.Error(t, cause)
	require.Equal(t, int32(1), hits.Load(), "等待超出预算时停止，不能截短后提前请求")

	oops := restyoops.Detect(resp, cause)
	require.True(t, oops.Retryable, "分类建议与自动重试预算分别处理")
	require.Equal(t, 2*time.Minute, oops.WaitTime)
}

// TestSetup_GuardsMixedConditions keeps extra repeat conditions from sending a POST again.
// TestSetup_GuardsMixedConditions 其他重试条件不论加在哪里，都不能放行未经允许的 POST 重发
func TestSetup_GuardsMixedConditions(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A client condition added before Setup
		// 调用 Setup 前就加到客户端上的条件
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client := resty.New()
		client.AddRetryCondition(func(*resty.Response, error) bool { return true })
		_, err := restyoops.Setup(client,
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		_, cause := client.R().Post(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(1), hits.Load(), "其他条件不能放行未经允许的 POST 重发")
	})

	t.Run("case-2", func(t *testing.T) {
		// A client condition added following Setup
		// 调用 Setup 后才加到客户端上的条件
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client := resty.New()
		_, err := restyoops.Setup(client,
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		client.AddRetryCondition(func(*resty.Response, error) bool { return true })
		_, cause := client.R().Post(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(1), hits.Load(), "其他条件不能放行未经允许的 POST 重发")
	})

	t.Run("case-3", func(t *testing.T) {
		// A condition added on the request itself
		// 加在单个请求上的条件
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		_, cause := client.R().AddRetryCondition(func(*resty.Response, error) bool { return true }).Post(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(1), hits.Load(), "其他条件不能放行未经允许的 POST 重发")
	})
}

// TestWithRepeatMethods_AllowsPost checks an explicit method allowance.
// TestWithRepeatMethods_AllowsPost 允许调用方自行承担重发非安全方法的责任
func TestWithRepeatMethods_AllowsPost(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
		restyoops.WithRepeatMethods("GET", "POST"),
	)
	require.NoError(t, err)
	_, cause := client.R().Post(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(4), hits.Load())
}

// TestSetup_ReportsFaultAsOops checks status faults through errors.As.
//
// TestSetup_ReportsFaultAsOops 验证状态码故障可以通过 errors.As 获取。
// 没有这一步，500 会伴随 nil 的 error 返回，在所有惯常的检查里都读作成功
func TestSetup_ReportsFaultAsOops(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	resp, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	var oops *restyoops.Oops
	require.True(t, errors.As(cause, &oops), "故障应当能被 errors.As 取出")
	require.Equal(t, restyoops.KindUpstream, oops.Kind)
	require.Equal(t, http.StatusServiceUnavailable, oops.StatusCode)
	require.Equal(t, http.MethodGet, oops.Method)
	require.Equal(t, 4, oops.Attempt, "尝试次数应当记在故障上")
	require.NotNil(t, resp, "响应仍然要交回调用方")
}

// TestWithFaultAsOops_KeepsRestyShape leaves resty's own shape untouched once disabled
// TestWithFaultAsOops_KeepsRestyShape 关掉之后保持 resty 原本的形态
func TestWithFaultAsOops_KeepsRestyShape(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
		restyoops.WithFaultAsOops(false),
	)
	require.NoError(t, err)
	resp, cause := client.R().Get(server.URL)
	require.NoError(t, cause, "关掉之后 500 仍然伴随 nil 的 error")

	oops := restyoops.Detect(resp, cause)
	require.NotNil(t, oops, "分类仍然拿得到")
}

// TestSetup_DefaultWaitLimit checks the default wait limit.
//
// TestSetup_DefaultWaitLimit 检查默认等待上限比 resty 默认的 2s 更长
func TestSetup_DefaultWaitLimit(t *testing.T) {
	client, err := restyoops.Setup(resty.New())
	require.NoError(t, err)
	require.Greater(t, client.RetryMaxWaitTime, 2*time.Second)
}

// TestSetup_WaitsAsAsked respects the endpoint's requested wait.
// TestSetup_WaitsAsAsked 按对端说明的时长停够了再重发
func TestSetup_WaitsAsAsked(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(1),
		restyoops.WithWaitTime(time.Millisecond, time.Minute),
	)

	require.NoError(t, err)
	since := time.Now()
	_, cause := client.R().Get(server.URL)
	elapsed := time.Since(since)
	require.Error(t, cause)

	require.Equal(t, int32(2), hits.Load())
	require.GreaterOrEqual(t, elapsed, time.Second)
}

// TestSetup_WaitsAsChecked respects a wait set on an Oops written as a plain struct value.
// TestSetup_WaitsAsChecked 检查函数直接写 WaitTime 时，按这个时长停够了再重发
func TestSetup_WaitsAsChecked(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, err := w.Write([]byte(`<html><body>please solve the captcha</body></html>`))
		assert.NoError(t, err)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(1),
		restyoops.WithWaitTime(time.Millisecond, time.Minute),
		restyoops.WithCheck(func(resp *resty.Response, _ error) *restyoops.Oops {
			return &restyoops.Oops{Kind: restyoops.KindBlock, Retryable: true, WaitTime: time.Second}
		}),
	)

	require.NoError(t, err)
	since := time.Now()
	_, cause := client.R().Get(server.URL)
	elapsed := time.Since(since)
	require.Error(t, cause)

	require.Equal(t, int32(2), hits.Load())
	require.GreaterOrEqual(t, elapsed, time.Second)
}

// Setup configures a client once; requests then return classified faults.
// Setup 一次装好策略，让每个调用点读起来就是普通的 Go 代码
func ExampleSetup() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(2),
		restyoops.WithWaitTime(time.Millisecond, time.Minute),
	)

	if err != nil {
		fmt.Println(err)
		return
	}
	_, cause := client.R().Get(server.URL)
	if cause != nil {
		if oops, ok := errors.AsType[*restyoops.Oops](cause); ok {
			fmt.Println("分类:", oops.Kind)
			fmt.Println("状态码:", oops.StatusCode)
			fmt.Println("尝试次数:", oops.Attempt)
		}
	}
	// Output:
	// 分类: UPSTREAM
	// 状态码: 503
	// 尝试次数: 3
}

// Detect classifies outcomes without repeating requests.
// Detect 回答一次已完成的调用碰到的问题，而不接管重试
func ExampleDetect() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	oops := restyoops.Detect(resty.New().R().Get(server.URL))
	fmt.Println("分类:", oops.Kind)
	fmt.Println("可重试:", oops.Retryable)
	fmt.Println("对端要求等待:", oops.WaitTime)
	// Output:
	// 分类: THROTTLE
	// 可重试: true
	// 对端要求等待: 30s
}
