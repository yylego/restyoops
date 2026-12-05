package restyoops_test

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

// TestWithStatus_OutranksKind lets a rule pinned to one status code overrule its kind
// TestWithStatus_OutranksKind 让针对单个状态码的规则压过其所属分类
func TestWithStatus_OutranksKind(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// With default rules a 403 goes out once
		// 默认规则下 403 只发一次
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusForbidden)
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
	})

	t.Run("case-2", func(t *testing.T) {
		// An endpoint can return 403 while warming up; that case deserves a second chance, unlike a firm rejection
		// 对端在预热期间返回 403 时值得再给一次机会，这跟单纯的拒绝不同
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New(),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
			restyoops.WithStatus(http.StatusForbidden, restyoops.Again(time.Millisecond)),
		)
		require.NoError(t, err)
		_, cause := client.R().Get(server.URL)
		require.Error(t, cause)
		require.Equal(t, int32(4), hits.Load())
	})
}

// TestWithKind_CoversWholeGroup decides a whole kind of fault in one stroke
// TestWithKind_CoversWholeGroup 一笔决定一整类故障
func TestWithKind_CoversWholeGroup(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
		restyoops.WithKind(restyoops.KindUpstream, restyoops.Abort()),
	)
	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(1), hits.Load())
}

// TestWithCheck_SeesPayload detects a captcha despite HTTP 200.
//
// TestWithCheck_SeesPayload 发现状态码掩盖住的故障，这正是检查函数存在的理由
// 对端返回状态码为 200 的验证码页面时，任何只看状态码的判断都会当成成功
func TestWithCheck_SeesPayload(t *testing.T) {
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
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
		restyoops.WithCheck(func(resp *resty.Response, _ error) *restyoops.Oops {
			if resp == nil || resp.RawResponse == nil {
				return nil
			}
			if !bytes.Contains(resp.Body(), []byte("captcha")) {
				return nil
			}
			return restyoops.NewOops(restyoops.KindBlock,
				errors.New("captcha page served"), restyoops.Abort())
		}),
	)

	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause, "200 之下的验证码页面也要被认出来")

	var oops *restyoops.Oops
	require.True(t, errors.As(cause, &oops))
	require.Equal(t, restyoops.KindBlock, oops.Kind)
	require.Equal(t, http.StatusOK, oops.StatusCode)
	require.False(t, oops.Retryable)
	require.Equal(t, int32(1), hits.Load(), "叫停之后不该再敲对端")
}

// TestWithCheck_SeesHeaders inspects response metadata in a custom check.
//
// TestWithCheck_SeesHeaders 证明检查函数能看到整个响应，包括响应头
func TestWithCheck_SeesHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Quota-State", "drained")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
		restyoops.WithCheck(func(resp *resty.Response, _ error) *restyoops.Oops {
			if resp == nil || resp.Header().Get("X-Quota-State") != "drained" {
				return nil
			}
			return restyoops.NewOops(restyoops.KindBusiness,
				errors.New("quota drained"), restyoops.Abort())
		}),
	)

	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	var oops *restyoops.Oops
	require.True(t, errors.As(cause, &oops))
	require.Equal(t, restyoops.KindBusiness, oops.Kind)
}

// TestWithCheck_CustomKind accepts endpoint-specific kinds.
//
// TestWithCheck_CustomKind 接受内置清单之外的分类，自定义分类同样走完重试流程
func TestWithCheck_CustomKind(t *testing.T) {
	const kindCustom = restyoops.Kind("CUSTOM")

	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
		restyoops.WithCheck(func(_ *resty.Response, _ error) *restyoops.Oops {
			return restyoops.NewOops(kindCustom, errors.New("resource not available"),
				restyoops.Again(time.Millisecond))
		}),
	)

	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	var oops *restyoops.Oops
	require.True(t, errors.As(cause, &oops))
	require.Equal(t, kindCustom, oops.Kind)
	require.Equal(t, int32(4), hits.Load())
}

// TestAgain_StatedZeroSurvives distinguishes zero from an unspecified wait.
//
// TestAgain_StatedZeroSurvives 把"故意写 0"和"没写"区分开
// 明确写下的 0 表示要最短等待，不能被当成没设置、换成默认值
func TestAgain_StatedZeroSurvives(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	t.Run("case-1", func(t *testing.T) {
		// An explicit zero counts as stated
		// 明确写下的 0 算已给出
		detective, err := restyoops.NewDetective(
			restyoops.WithStatus(http.StatusInternalServerError, restyoops.Again(0)),
		)
		require.NoError(t, err)
		waitTime, given := restyoops.WaitTimeOf(detective.Detect(resty.New().R().Get(server.URL)))
		require.True(t, given)
		require.Equal(t, time.Duration(0), waitTime)
	})

	t.Run("case-2", func(t *testing.T) {
		// No duration leaves the wait to backoff
		// 没写时长，交给退避算法
		detective, err := restyoops.NewDetective(
			restyoops.WithStatus(http.StatusInternalServerError, restyoops.Again()),
		)
		require.NoError(t, err)
		waitTime, given := restyoops.WaitTimeOf(detective.Detect(resty.New().R().Get(server.URL)))
		require.False(t, given)
		require.Equal(t, time.Duration(0), waitTime)
	})
}

// TestAgain_StatedWaitStaysFlat checks fixed waits across attempts.
// TestAgain_StatedWaitStaysFlat 让给定的等待时长保持不变，而不是每次尝试都增长
func TestAgain_StatedWaitStaysFlat(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(10*time.Millisecond, time.Minute),
		restyoops.WithStatus(http.StatusInternalServerError, restyoops.Again(20*time.Millisecond)),
	)

	require.NoError(t, err)
	since := time.Now()
	_, cause := client.R().Get(server.URL)
	elapsed := time.Since(since)
	require.Error(t, cause)

	require.Equal(t, int32(4), hits.Load())
	require.GreaterOrEqual(t, elapsed, 60*time.Millisecond, "三次等待都该真的等到")
	require.Less(t, elapsed, 500*time.Millisecond, "给定时长不该随尝试次数增长")
}

// TestWithRepeats_Zero sends the request once and lets its verdict stand
// TestWithRepeats_Zero 只发一次请求，结果就是最终结果
func TestWithRepeats_Zero(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(), restyoops.WithRepeats(0))
	require.NoError(t, err)
	_, cause := client.R().Get(server.URL)
	require.Error(t, cause)

	require.Equal(t, int32(1), hits.Load())
}

// Custom checks interpret endpoint-specific response content.
// 检查函数读出状态码掩盖的东西，因为只有调用方了解对端
func ExampleWithCheck() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(`<html>please solve the captcha</html>`)); err != nil {
			log.Printf("RESPONSE WRITE: %v", err)
		}
	}))
	defer server.Close()

	client, err := restyoops.Setup(resty.New(),
		restyoops.WithRepeats(0),
		restyoops.WithCheck(func(resp *resty.Response, _ error) *restyoops.Oops {
			if resp == nil || !bytes.Contains(resp.Body(), []byte("captcha")) {
				return nil // 不是验证码页面，交还给内置检测 // not a captcha page, hand it back
			}
			return restyoops.NewOops(restyoops.KindBlock,
				errors.New("captcha page served"), restyoops.Abort())
		}),
	)

	if err != nil {
		fmt.Println(err)
		return
	}
	_, cause := client.R().Get(server.URL)

	if oops, ok := errors.AsType[*restyoops.Oops](cause); ok {
		fmt.Println("分类:", oops.Kind)
		fmt.Println("状态码:", oops.StatusCode)
		fmt.Println("可重试:", oops.Retryable)
		fmt.Println("原因:", oops.Cause)
	}
	// Output:
	// 分类: BLOCK
	// 状态码: 200
	// 可重试: false
	// 原因: captcha page served
}
