package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeUpstream points the upstream call at srv with tiny retry delays and
// restores the real settings when the test ends.
func fakeUpstream(t *testing.T, handler http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	url, delays, idle, max := deepInfraURL, agentChatRetryDelays, agentChatIdleTimeout, agentChatMaxStream
	deepInfraURL = srv.URL
	agentChatRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() {
		deepInfraURL, agentChatRetryDelays, agentChatIdleTimeout, agentChatMaxStream = url, delays, idle, max
	})
	return &calls
}

const toolCallStream = `data: {"choices":[{"delta":{"role":"assistant","content":""}}]}

: keep-alive

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_dashboard","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"id\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"7}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"get_script","arguments":"{\"id\":3}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":10}}

data: [DONE]
`

func TestReadChatStreamToolCalls(t *testing.T) {
	msg, _, err := readChatStream(strings.NewReader(toolCallStream))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Role != "assistant" || msg.Content != nil {
		t.Fatalf("role %q content %v, want assistant and nil content", msg.Role, msg.Content)
	}
	if len(msg.ToolCalls) != 2 {
		t.Fatalf("got %d tool calls, want 2", len(msg.ToolCalls))
	}
	first := msg.ToolCalls[0]
	if first.ID != "call_1" || first.Type != "function" || first.Function.Name != "get_dashboard" || first.Function.Arguments != `{"id":7}` {
		t.Errorf("first call = %+v", first)
	}
	if second := msg.ToolCalls[1]; second.ID != "call_2" || second.Function.Arguments != `{"id":3}` {
		t.Errorf("second call = %+v", second)
	}
}

func TestReadChatStreamText(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"lo.\"},\"finish_reason\":\"stop\"}]}\n\n"
	msg, _, err := readChatStream(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content == nil || *msg.Content != "Hello." || msg.ToolCalls != nil {
		t.Fatalf("got %+v", msg)
	}
}

func TestReadChatStreamFailures(t *testing.T) {
	cases := map[string]string{
		"truncated":   "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n",
		"error event": "data: {\"error\":{\"message\":\"overloaded\"}}\n\n",
		"bad json":    "data: {nope\n\n",
		"no choices":  "data: {\"choices\":[],\"usage\":{}}\n\ndata: [DONE]\n\n",
		"only done":   "data: [DONE]\n\n",
		"nameless call": "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{}\"}}]}}]}\n\n" +
			"data: [DONE]\n\n",
	}
	for name, stream := range cases {
		if _, _, err := readChatStream(strings.NewReader(stream)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestCallDeepInfraRetriesTransientFailures(t *testing.T) {
	var n atomic.Int32
	calls := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"cut\"}}]}\n\n") // drops mid-answer
		default:
			fmt.Fprint(w, okStream)
		}
	})
	msg, usage, err := callDeepInfra(context.Background(), "prompt", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if *msg.Content != "ok" || calls.Load() != 3 {
		t.Fatalf("content %q after %d calls, want ok after 3", *msg.Content, calls.Load())
	}
	if usage.CostUSD == nil || *usage.CostUSD != 0.0021 || usage.PromptTokens != 10 || usage.CompletionTokens != 2 {
		t.Fatalf("usage %+v, want the usage chunk's tokens and cost", usage)
	}
}

// okStream is a finished answer with the usage chunk the budget needs.
const okStream = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"estimated_cost\":0.0021}}\n\n" +
	"data: [DONE]\n\n"

func TestCallDeepInfraRequiresACost(t *testing.T) {
	fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"include_usage":true`) {
			t.Error("request does not ask for usage")
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	_, _, err := callDeepInfra(context.Background(), "prompt", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "estimated_cost") {
		t.Fatalf("got %v, want an unpriced call refused", err)
	}
}

func TestCallDeepInfraGivesUpAfterRetries(t *testing.T) {
	calls := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if _, _, err := callDeepInfra(context.Background(), "prompt", nil, nil); err == nil {
		t.Fatal("want an error")
	}
	if calls.Load() != 3 {
		t.Fatalf("got %d calls, want 3 (one try, two retries)", calls.Load())
	}
}

func TestCallDeepInfraDoesNotRetryClientErrors(t *testing.T) {
	calls := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	if _, _, err := callDeepInfra(context.Background(), "prompt", nil, nil); err == nil {
		t.Fatal("want an error")
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d calls, want 1", calls.Load())
	}
}

func TestCallDeepInfraIdleTimeout(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select { // then goes silent
		case <-release:
		case <-r.Context().Done():
		}
	})
	agentChatIdleTimeout = 50 * time.Millisecond
	_, _, err := callDeepInfra(context.Background(), "prompt", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "sent nothing for") {
		t.Fatalf("got %v, want the idle timeout named", err)
	}
}

func TestCallDeepInfraCapsStreamSize(t *testing.T) {
	calls := fakeUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 100; i++ {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"xxxxxxxxxx\"}}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	agentChatMaxStream = 1000
	_, _, err := callDeepInfra(context.Background(), "prompt", nil, nil)
	if !errors.Is(err, errUpstreamTooLarge) {
		t.Fatalf("got %v, want errUpstreamTooLarge", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d calls, want 1 (an oversized stream is not retried)", calls.Load())
	}
}
