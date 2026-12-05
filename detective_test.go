package restyoops_test

import (
	"errors"
	"io"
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

// TestNewDetective_InvalidConfig rejects invalid repeat counts and wait bounds.
// TestNewDetective_InvalidConfig 验证非法重试次数与等待范围被拒绝。
func TestNewDetective_InvalidConfig(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// A negative repeat count
		// 重试次数为负数
		detective, err := restyoops.NewDetective(restyoops.WithRepeats(-1))
		require.EqualError(t, err, "restyoops: repeats must be >= 0, got -1")
		require.Nil(t, detective)

		client, err := restyoops.Setup(resty.New(), restyoops.WithRepeats(-1))
		require.EqualError(t, err, "restyoops: repeats must be >= 0, got -1")
		require.Nil(t, client)
	})

	t.Run("case-2", func(t *testing.T) {
		// A negative base wait
		// 基础等待为负数
		detective, err := restyoops.NewDetective(restyoops.WithWaitTime(-time.Second, time.Second))
		require.EqualError(t, err, "restyoops: waitTime must be >= 0, got -1s")
		require.Nil(t, detective)

		client, err := restyoops.Setup(resty.New(), restyoops.WithWaitTime(-time.Second, time.Second))
		require.EqualError(t, err, "restyoops: waitTime must be >= 0, got -1s")
		require.Nil(t, client)
	})

	t.Run("case-3", func(t *testing.T) {
		// A wait limit below the base wait
		// 等待上限比基础等待还短
		detective, err := restyoops.NewDetective(restyoops.WithWaitTime(2*time.Second, time.Second))
		require.EqualError(t, err, "restyoops: maxWaitTime must be >= waitTime (2s), got 1s")
		require.Nil(t, detective)

		client, err := restyoops.Setup(resty.New(), restyoops.WithWaitTime(2*time.Second, time.Second))
		require.EqualError(t, err, "restyoops: maxWaitTime must be >= waitTime (2s), got 1s")
		require.Nil(t, client)
	})
}

// TestDetective_Setup installs a built Detective on a client and hands back that same client.
// TestDetective_Setup 把构造好的 Detective 装到客户端上，并交回同一个客户端
func TestDetective_Setup(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	detective, err := restyoops.NewDetective(
		restyoops.WithRepeats(2),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)

	client := resty.New()
	require.Same(t, client, detective.Setup(client))

	_, cause := client.R().Get(server.URL)
	oops, ok := errors.AsType[*restyoops.Oops](cause)
	require.True(t, ok)
	require.Equal(t, restyoops.KindUpstream, oops.Kind)
	require.Equal(t, 3, oops.Attempt)
	require.Equal(t, int32(3), hits.Load())
}

// trackedStream counts the times a response stream gets closed.
// trackedStream 记下响应流被关闭了几次，只有包一层才看得到这个次数
type trackedStream struct {
	io.ReadCloser
	closes int
}

func (b *trackedStream) Close() error {
	b.closes++
	return b.ReadCloser.Close()
}

// trackedTransport wraps each response stream it hands out in a trackedStream.
// trackedTransport 把交出去的每个响应流都包成 trackedStream，按到达顺序留着
type trackedTransport struct {
	base    *http.Transport
	streams []*trackedStream
}

func (t *trackedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	b := &trackedStream{ReadCloser: resp.Body}
	t.streams = append(t.streams, b)
	resp.Body = b
	return resp, nil
}

// TestSetup_ClosesResponses checks response cleanup across repeated HTTP requests.
// TestSetup_ClosesResponses 验证重复请求时关闭被替代的响应体。
func TestSetup_ClosesResponses(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// Stream mode: each replaced response is closed once, the last one stays open to be read
		// 流模式：被替代的响应各关一次，最后一个留给调用方读
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, err := io.WriteString(w, "fault")
			assert.NoError(t, err)
		}))
		defer server.Close()

		transport := &trackedTransport{base: http.DefaultTransport.(*http.Transport).Clone()}
		defer transport.base.CloseIdleConnections()
		t.Cleanup(func() {
			for _, b := range transport.streams {
				require.NoError(t, b.Close())
			}
		})

		client, err := restyoops.Setup(resty.New().SetTransport(transport).SetDoNotParseResponse(true),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, err := client.R().Get(server.URL)
		require.NoError(t, err)
		require.Equal(t, http.StatusInternalServerError, resp.StatusCode())
		require.Len(t, transport.streams, 4)
		require.Equal(t, 1, transport.streams[0].closes)
		require.Equal(t, 1, transport.streams[1].closes)
		require.Equal(t, 1, transport.streams[2].closes)

		content, err := io.ReadAll(resp.RawBody())
		require.NoError(t, err)
		require.Equal(t, "fault", string(content))
		require.Equal(t, 0, transport.streams[3].closes)
	})

	t.Run("case-2", func(t *testing.T) {
		// Parsed mode: resty closes each response once it finishes reading, then the repeat hook closes it again
		// 解析模式：resty 读完先关一次，重试钩子再关一次
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, err := io.WriteString(w, "fault")
			assert.NoError(t, err)
		}))
		defer server.Close()

		transport := &trackedTransport{base: http.DefaultTransport.(*http.Transport).Clone()}
		defer transport.base.CloseIdleConnections()
		t.Cleanup(func() {
			for _, b := range transport.streams {
				require.NoError(t, b.Close())
			}
		})

		client, err := restyoops.Setup(resty.New().SetTransport(transport).SetDoNotParseResponse(false),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		resp, err := client.R().Get(server.URL)
		require.Error(t, err)
		require.Equal(t, http.StatusInternalServerError, resp.StatusCode())
		require.Len(t, transport.streams, 4)
		require.Equal(t, 2, transport.streams[0].closes)
		require.Equal(t, 2, transport.streams[1].closes)
		require.Equal(t, 2, transport.streams[2].closes)
	})
}

// TestSetup_DeclinedRepeatKeepsResponse checks stream access when RetryAfter vetoes a repeat.
// TestSetup_DeclinedRepeatKeepsResponse 验证否决重试后仍能读取响应流。
func TestSetup_DeclinedRepeatKeepsResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, err := io.WriteString(w, "wait")
		assert.NoError(t, err)
	}))
	defer server.Close()

	transport := &trackedTransport{base: http.DefaultTransport.(*http.Transport).Clone()}
	defer transport.base.CloseIdleConnections()
	client, err := restyoops.Setup(resty.New().SetTransport(transport).SetDoNotParseResponse(true),
		restyoops.WithRepeats(3),
		restyoops.WithWaitTime(time.Millisecond, time.Second),
	)
	require.NoError(t, err)
	// A request condition accepts first, so RetryAfter must reject the excessive wait.
	// 请求级条件先放行，随后由 RetryAfter 否决超出上限的等待。
	resp, err := client.R().AddRetryCondition(func(*resty.Response, error) bool { return true }).Get(server.URL)
	require.Error(t, err)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode())
	t.Cleanup(func() { require.NoError(t, resp.RawBody().Close()) })
	require.Len(t, transport.streams, 1)

	content, err := io.ReadAll(resp.RawBody())
	require.NoError(t, err)
	require.Equal(t, "wait", string(content))
	require.Equal(t, 0, transport.streams[0].closes)
}

// TestSetup_RequestReuseKeepsResponse checks that completed executions release stream ownership.
// TestSetup_RequestReuseKeepsResponse 验证复用请求不会关闭已交给调用方的响应流。
func TestSetup_RequestReuseKeepsResponse(t *testing.T) {
	t.Run("case-1", func(t *testing.T) {
		// The first request succeeds
		// 第一次调用正常返回
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/fault" {
				w.WriteHeader(http.StatusInternalServerError)
			}
			_, err := io.WriteString(w, "payload")
			assert.NoError(t, err)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New().SetDoNotParseResponse(true),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		req := client.R()
		first, err := req.Get(server.URL + "/fault")
		require.NoError(t, err)
		require.NotNil(t, first)
		t.Cleanup(func() { require.NoError(t, first.RawBody().Close()) })

		second, err := req.Get(server.URL + "/ok")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, second.RawBody().Close()) })

		content, err := io.ReadAll(first.RawBody())
		require.NoError(t, err)
		require.Equal(t, "payload", string(content))
	})

	t.Run("case-2", func(t *testing.T) {
		// The first request fails once RetryAfter declines the stated wait
		// 第一次调用因 RetryAfter 否决对端要求的等待而返回错误
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/fault" {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusInternalServerError)
			}
			_, err := io.WriteString(w, "payload")
			assert.NoError(t, err)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New().SetDoNotParseResponse(true),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		req := client.R()
		req.AddRetryCondition(func(resp *resty.Response, _ error) bool {
			return resp.StatusCode() == http.StatusInternalServerError
		})
		first, err := req.Get(server.URL + "/fault")
		require.Error(t, err)
		require.NotNil(t, first)
		t.Cleanup(func() { require.NoError(t, first.RawBody().Close()) })

		second, err := req.Get(server.URL + "/ok")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, second.RawBody().Close()) })

		content, err := io.ReadAll(first.RawBody())
		require.NoError(t, err)
		require.Equal(t, "payload", string(content))
	})

	t.Run("case-3", func(t *testing.T) {
		// The repeat hook panics during the first request
		// 第一次调用时重试钩子 panic
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/fault" {
				w.WriteHeader(http.StatusInternalServerError)
			}
			_, err := io.WriteString(w, "payload")
			assert.NoError(t, err)
		}))
		defer server.Close()

		client, err := restyoops.Setup(resty.New().SetDoNotParseResponse(true),
			restyoops.WithRepeats(3),
			restyoops.WithWaitTime(time.Millisecond, time.Second),
		)
		require.NoError(t, err)
		req := client.R()
		var first *resty.Response
		client.AddRetryHook(func(resp *resty.Response, _ error) {
			first = resp
			panic("hook fault")
		})
		require.PanicsWithValue(t, "hook fault", func() { _, _ = req.Get(server.URL + "/fault") })
		require.NotNil(t, first)
		t.Cleanup(func() { require.NoError(t, first.RawBody().Close()) })

		second, err := req.Get(server.URL + "/ok")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, second.RawBody().Close()) })

		content, err := io.ReadAll(first.RawBody())
		require.NoError(t, err)
		require.Equal(t, "payload", string(content))
	})
}
