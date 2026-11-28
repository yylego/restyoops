package restyoops_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/require"
	"github.com/yylego/restyoops"
)

// TestNewDetective_InvalidConfig rejects invalid repeat counts and wait bounds.
// TestNewDetective_InvalidConfig 验证非法重试次数与等待范围被拒绝。
func TestNewDetective_InvalidConfig(t *testing.T) {
	for _, item := range []struct {
		name   string
		option restyoops.Option
		want   string
	}{
		{"repeats", restyoops.WithRepeats(-1), "restyoops: repeats must be >= 0, got -1"},
		{"wait", restyoops.WithWaitTime(-time.Second, time.Second), "restyoops: waitTime must be >= 0, got -1s"},
		{"bounds", restyoops.WithWaitTime(2*time.Second, time.Second), "restyoops: maxWaitTime must be >= waitTime (2s), got 1s"},
	} {
		t.Run(item.name, func(t *testing.T) {
			detective, err := restyoops.NewDetective(item.option)
			require.EqualError(t, err, item.want)
			require.Nil(t, detective)
			client, err := restyoops.Setup(resty.New(), item.option)
			require.EqualError(t, err, item.want)
			require.Nil(t, client)
		})
	}
}

type trackedBody struct {
	io.ReadCloser
	closes int
}

func (b *trackedBody) Close() error {
	b.closes++
	return b.ReadCloser.Close()
}

type trackedTransport struct {
	base   *http.Transport
	bodies []*trackedBody
}

func (t *trackedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	b := &trackedBody{ReadCloser: resp.Body}
	t.bodies = append(t.bodies, b)
	resp.Body = b
	return resp, nil
}

// TestSetup_ClosesResponses checks response cleanup across repeated HTTP requests.
// TestSetup_ClosesResponses 验证重复请求时关闭被替代的响应体。
func TestSetup_ClosesResponses(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "parsed"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, err := io.WriteString(w, "fault")
				if err != nil {
					t.Errorf("response write: %v", err)
				}
			}))
			defer endpoint.Close()
			transport := &trackedTransport{base: http.DefaultTransport.(*http.Transport).Clone()}
			defer transport.base.CloseIdleConnections()
			t.Cleanup(func() {
				for _, b := range transport.bodies {
					require.NoError(t, b.Close())
				}
			})
			client, err := restyoops.Setup(resty.New().SetTransport(transport).SetDoNotParseResponse(stream), quick()...)
			require.NoError(t, err)
			resp, err := client.R().Get(endpoint.URL)
			if stream {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			require.Equal(t, http.StatusInternalServerError, resp.StatusCode())
			require.Len(t, transport.bodies, 4)
			wantCloses := 2 // Resty closes parsed responses before the repeat hook.
			if stream {
				wantCloses = 1
			}
			for i, b := range transport.bodies[:3] {
				require.Equal(t, wantCloses, b.closes, "attempt %d must close its response", i+1)
			}
			if stream {
				content, err := io.ReadAll(resp.RawBody())
				require.NoError(t, err)
				require.Equal(t, "fault", string(content))
				require.Equal(t, 0, transport.bodies[3].closes)
			}
		})
	}
}

// TestSetup_DeclinedRepeatKeepsResponse checks stream access when RetryAfter vetoes a repeat.
// TestSetup_DeclinedRepeatKeepsResponse 验证否决重试后仍能读取响应流。
func TestSetup_DeclinedRepeatKeepsResponse(t *testing.T) {
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, err := io.WriteString(w, "wait")
		if err != nil {
			t.Errorf("response write: %v", err)
		}
	}))
	defer endpoint.Close()
	transport := &trackedTransport{base: http.DefaultTransport.(*http.Transport).Clone()}
	defer transport.base.CloseIdleConnections()
	client, err := restyoops.Setup(resty.New().SetTransport(transport).SetDoNotParseResponse(true), quick()...)
	require.NoError(t, err)
	// A request condition accepts first, so RetryAfter must reject the excessive wait.
	// 请求级条件先放行，随后由 RetryAfter 否决超出上限的等待。
	resp, err := client.R().AddRetryCondition(func(*resty.Response, error) bool { return true }).Get(endpoint.URL)
	require.Error(t, err)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode())
	t.Cleanup(func() { require.NoError(t, resp.RawBody().Close()) })
	require.Len(t, transport.bodies, 1)
	content, err := io.ReadAll(resp.RawBody())
	require.NoError(t, err)
	require.Equal(t, "wait", string(content))
	require.Equal(t, 0, transport.bodies[0].closes)
}

// TestSetup_RequestReuseKeepsResponse checks that completed executions release stream ownership.
// TestSetup_RequestReuseKeepsResponse 验证复用请求不会关闭已交给调用方的响应流。
func TestSetup_RequestReuseKeepsResponse(t *testing.T) {
	for _, outcome := range []string{"success", "error", "panic"} {
		t.Run(outcome, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/fault" {
					if outcome == "error" {
						w.Header().Set("Retry-After", "120")
					}
					w.WriteHeader(http.StatusInternalServerError)
				}
				if _, err := io.WriteString(w, "payload"); err != nil {
					t.Errorf("response write: %v", err)
				}
			}))
			defer endpoint.Close()
			client, err := restyoops.Setup(resty.New().SetDoNotParseResponse(true), quick()...)
			require.NoError(t, err)
			req := client.R()
			var first *resty.Response
			if outcome == "error" {
				req.AddRetryCondition(func(resp *resty.Response, _ error) bool {
					return resp.StatusCode() == http.StatusInternalServerError
				})
			}
			if outcome == "panic" {
				client.AddRetryHook(func(resp *resty.Response, _ error) {
					first = resp
					panic("hook fault")
				})
				require.PanicsWithValue(t, "hook fault", func() { _, _ = req.Get(endpoint.URL + "/fault") })
			} else {
				first, err = req.Get(endpoint.URL + "/fault")
				if outcome == "error" {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
			}
			require.NotNil(t, first)
			t.Cleanup(func() { require.NoError(t, first.RawBody().Close()) })
			second, err := req.Get(endpoint.URL + "/ok")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, second.RawBody().Close()) })
			content, err := io.ReadAll(first.RawBody())
			require.NoError(t, err)
			require.Equal(t, "payload", string(content))
		})
	}
}
