package upstream

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

const (
	finishOnlyJSON      = `{"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`
	finishReasoningJSON = `{"choices":[{"index":0,"delta":{"reasoning_content":"private-thought"}}]}`
	finishPrefixJSON    = `{"id":"synthetic-id","choices":[{"index":1,"delta":{"content":"first-part","tool_calls":[{"index":0,"id":"call-1","function":{"name":"lookup","arguments":"{"}}]}}]}`
	finishMixedJSON     = `{"model":"private-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"},{"index":1,"delta":{"content":"last-part","reasoning_content":"private-thought","tool_calls":[{"index":0,"function":{"name":"lookup","arguments":"\"key\":\"private-arg\"}"}}]},"finish_reason":"error"},{"index":2,"delta":{},"finish_reason":"length"}]}`
	finishUsageJSON     = `{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`
	finishWantMarker    = `{"error":{"message":"upstream returned finish_reason=error","type":"upstream_error","code":"finish_reason_error"}}`
)

func finishTestStream(frames ...string) string {
	return "data: " + strings.Join(frames, "\n\ndata: ") + "\n\ndata: [DONE]\n\n"
}

func TestFinishErrorFirstFrame(t *testing.T) {
	input := finishTestStream(finishOnlyJSON)
	w := httptest.NewRecorder()
	var observed []string
	err := StreamHint(w, strings.NewReader(input), nil, WithErrorFrameObserver(func(payload string) {
		if w.Body.Len() != 0 {
			t.Error("failure reported after writing the first frame")
		}
		observed = append(observed, payload)
	}))
	if err != nil || w.Code != http.StatusOK || len(observed) != 1 || observed[0] != finishWantMarker {
		t.Fatalf("status=%d err=%v observed=%q", w.Code, err, observed)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"finish_reason":"error"`) || !strings.HasSuffix(body, finishTestStream(finishWantMarker)) ||
		strings.Count(body, "data: ") != 3 || strings.Count(body, "[DONE]") != 1 {
		t.Fatalf("unexpected failure stream: %s", body)
	}
}

func TestFinishErrorAggregate(t *testing.T) {
	for name, input := range map[string]string{
		"first":     finishTestStream(finishOnlyJSON),
		"reasoning": finishTestStream(finishReasoningJSON, finishOnlyJSON),
		"mixed":     finishTestStream(finishPrefixJSON, finishMixedJSON, finishUsageJSON),
		"laterStop": finishTestStream(finishOnlyJSON, `{"choices":[{"finish_reason":"stop"}]}`),
		"eof":       "data: " + finishOnlyJSON,
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := Aggregate(strings.NewReader(input))
			if resp != nil || err == nil || err.Error() != "upstream returned finish_reason=error" ||
				IsEmptyStreamError(err) || IsReasoningOnlyError(err) {
				t.Fatalf("want safe non-retryable failure, got resp=%v err=%v", resp, err)
			}
		})
	}
}

func TestFinishErrorPreservesDeltasAndUsage(t *testing.T) {
	input := finishTestStream(finishPrefixJSON, finishMixedJSON, finishOnlyJSON, finishUsageJSON) +
		finishTestStream(`{"error":{"message":"after-done"}}`)
	w := httptest.NewRecorder()
	var observed []string
	err := StreamHint(w, strings.NewReader(input), nil, WithErrorFrameObserver(func(payload string) {
		if strings.Contains(w.Body.String(), "last-part") {
			t.Error("failure reported after writing the affected delta")
		}
		observed = append(observed, payload)
	}))
	if err != nil || len(observed) != 1 || observed[0] != finishWantMarker {
		t.Fatalf("observer must receive only the safe marker: %q err=%v", observed, err)
	}
	body := w.Body.String()
	for _, part := range []string{"first-part", "last-part", "private-thought", "call-1", "lookup", "private-arg", `"total_tokens":5`, finishWantMarker, "[DONE]"} {
		if strings.Count(body, part) != 1 {
			t.Fatalf("want %q exactly once: %s", part, body)
		}
	}
	if strings.Contains(body, "after-done") || !strings.HasSuffix(body, finishTestStream(finishWantMarker)) {
		t.Fatalf("unexpected stream tail: %s", body)
	}
	// 按客户端收到的顺序拼回工具参数，确保规范化没有丢片或重复。
	var args string
	for _, event := range strings.Split(body, "\n\n") {
		if event == "" || event == "data: [DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct{ Arguments string }
					} `json:"tool_calls"`
				}
			}
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(event, "data: ")), &chunk); err != nil {
			t.Fatal(err)
		}
		for _, choice := range chunk.Choices {
			for _, call := range choice.Delta.ToolCalls {
				args += call.Function.Arguments
			}
		}
	}
	if args != `{"key":"private-arg"}` {
		t.Fatalf("unexpected tool arguments: %q", args)
	}
}

type finishBrokenWriter struct{ http.ResponseWriter }

func (finishBrokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestFinishErrorWriteFailure(t *testing.T) {
	w := finishBrokenWriter{httptest.NewRecorder()}
	var observed string
	err := StreamHint(w, strings.NewReader(finishTestStream(finishMixedJSON)), nil,
		WithErrorFrameObserver(func(payload string) { observed = payload }))
	if !errors.Is(err, io.ErrClosedPipe) || observed != finishWantMarker {
		t.Fatalf("want safe observation before write failure, got %q err=%v", observed, err)
	}
}

func TestFinishErrorReadFailure(t *testing.T) {
	input := io.MultiReader(strings.NewReader("data: "+finishMixedJSON+"\n\n"), iotest.ErrReader(io.ErrUnexpectedEOF))
	resp, err := Aggregate(input)
	if resp != nil || err == nil || err.Error() != "upstream returned finish_reason=error" {
		t.Fatalf("read failure hid the observed failure: %v", err)
	}
}

func TestFinishErrorExplicitPriority(t *testing.T) {
	const explicit = `{"error":{"message":"explicit"},"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`
	w := httptest.NewRecorder()
	var observed []string
	err := StreamHint(w, strings.NewReader(finishTestStream(explicit)), nil, WithErrorFrameObserver(func(payload string) {
		observed = append(observed, payload)
	}))
	if err != nil || len(observed) != 1 || observed[0] != explicit || w.Body.String() != finishTestStream(explicit) {
		t.Fatalf("explicit error was replaced: %s observed=%q err=%v", w.Body, observed, err)
	}
	if resp, err := Aggregate(strings.NewReader(finishTestStream(explicit))); resp != nil || err == nil || err.Error() != "upstream returned an error frame" {
		t.Fatalf("expected safe explicit error, got %v", err)
	}
}

func TestFinishErrorBusinessPriority(t *testing.T) {
	for _, tc := range []struct {
		frame string
		kind  ErrKind
	}{
		{`{"code":6021,"msg":"queue.full.title"}`, ErrModelBusy},
		{`{"error":{"code":6004,"message":"quota"}}`, ErrSoftRate},
	} {
		for _, input := range []string{
			finishTestStream(finishOnlyJSON, finishUsageJSON, tc.frame),
			finishTestStream(finishUsageJSON, tc.frame, finishOnlyJSON),
		} {
			w := httptest.NewRecorder()
			var last string
			err := StreamHint(w, strings.NewReader(input), nil, WithErrorFrameObserver(func(payload string) { last = payload }))
			if err != nil || last != tc.frame || FrameKind(last) != tc.kind || strings.Contains(w.Body.String(), finishWantMarker) {
				t.Fatalf("lost stream classification %v: last=%q err=%v", tc.kind, last, err)
			}
			resp, err := Aggregate(strings.NewReader(input))
			var business *Error
			if !errors.As(err, &business) || business.Kind != tc.kind || business.Status != http.StatusTooManyRequests {
				t.Fatalf("lost aggregate classification %v: %v", tc.kind, err)
			}
			if usage, _ := resp["usage"].(map[string]any); usage["total_tokens"] != float64(5) {
				t.Fatal("lost usage preceding business error")
			}
		}
	}
}

func TestFinishErrorNegativeCases(t *testing.T) {
	for name, frame := range map[string]string{
		"stop":       `{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		"length":     `{"choices":[{"finish_reason":"length"}],"usage":{"completion_tokens":0,"total_tokens":0}}`,
		"tool_calls": `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"ok","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		"content":    `{"finish_reason":"error","choices":[{"delta":{"content":"error","finish_reason":"error"}}]}`,
		"near":       `{"choices":[{"finish_reason":"ERROR"},{"finish_reason":" error"},{"finish_reason":"error "},{"finish_reason":"error_code"}]}`,
		"wrongType":  `{"choices":[null,4,{},{"finish_reason":null},{"finish_reason":["error"]},{"finish_reason":{"error":1}}]}`,
		"zeroUsage":  `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`,
	} {
		t.Run(name, func(t *testing.T) {
			input := finishTestStream(frame) + finishTestStream(finishOnlyJSON)
			w := httptest.NewRecorder()
			err := StreamHint(w, strings.NewReader(input), nil, WithErrorFrameObserver(func(string) {
				t.Error("false failure observation")
			}))
			if err != nil || strings.Contains(w.Body.String(), "finish_reason_error") || strings.Count(w.Body.String(), "[DONE]") != 1 {
				t.Fatalf("unexpected stream: %s err=%v", w.Body, err)
			}
			if resp, err := Aggregate(strings.NewReader(input)); err != nil || resp == nil {
				t.Fatalf("unexpected aggregate failure: %v", err)
			}
		})
	}
}
