package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/zerowrap"

	"bnema.dev/nefervox/internal/domain"
)

// runLoggedCommand runs one command that looks, fails a typing action and
// finishes, logging at level.
func runLoggedCommand(t *testing.T, level string) string {
	t.Helper()
	var logs bytes.Buffer
	f := newAgentFixture(t)
	f.a.Log = zerowrap.New(zerowrap.Config{Level: level, Format: "json", Output: &logs})
	f.a.Provider, f.a.Model = "anthropic", "claude-test"
	f.ready()
	long := strings.Repeat("é", 600)
	f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolLook}).
		Return(domain.ToolResult{Text: long, Image: []byte("PNG-BYTES-SECRET")}, nil).Once()
	f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolTypeText, Text: "TYPED-SECRET"}).
		Return(domain.ToolResult{}, fmt.Errorf("%w: TOOL-ERROR-SECRET", domain.ErrActionFailed)).Once()
	f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
		act(domain.ToolCall{ID: "c1", Name: "look", Args: []byte(`{}`)})
		act(domain.ToolCall{ID: "c2", Name: "type_text", Args: []byte(`{"text":"TYPED-SECRET"}`)})
		act(domain.ToolCall{ID: "c3", Name: "finish", Args: []byte(`{"summary":"SUMMARY-SECRET"}`)})
		return 3, nil
	})
	f.ws.EXPECT().Keep(mock.Anything).Return("", nil).Once()
	_, err := f.submit(t.Context()) // the transcript is "request"
	require.NoError(t, err)
	return logs.String()
}

func TestAgentInfoLogHoldsNoText(t *testing.T) {
	logs := runLoggedCommand(t, "info")
	require.Equal(t, 1, strings.Count(logs, "\n"), logs)
	require.Contains(t, logs, `"message":"agent command"`)
	for _, secret := range []string{"SECRET", "request", "é", "err_text", `"debug"`} {
		require.NotContains(t, logs, secret)
	}
}

func TestAgentDebugLogsToolCalls(t *testing.T) {
	logs := runLoggedCommand(t, "debug")
	require.Contains(t, logs, `{"level":"debug","component":"agent","mode":"headless","provider":"anthropic","model":"claude-test","text":"request",`)
	require.Contains(t, logs, `"tool":"look","call_id":"c1","args":{},"result":"`+strings.Repeat("é", debugResultRunes)+`…","is_error":false,"image_bytes":16,`)
	require.Contains(t, logs, `"tool":"type_text","call_id":"c2","args":{"text":"TYPED-SECRET"},"result":"`+domain.ErrActionFailed.Error()+`: TOOL-ERROR-SECRET","is_error":true,`)
	require.Contains(t, logs, `"tool":"finish","call_id":"c3","args":{"summary":"SUMMARY-SECRET"},"result":"ok","is_error":false,`)
	require.Contains(t, logs, `{"level":"debug","component":"agent","summary":"SUMMARY-SECRET","artifact":"",`)
	require.Contains(t, logs, `"message":"agent command start"`)
	require.Contains(t, logs, `"message":"agent summary"`)
	require.NotContains(t, logs, "PNG-BYTES-SECRET", "images are logged by size only")
}

func TestAgentDebugLogsErrorText(t *testing.T) {
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			var logs bytes.Buffer
			f := newAgentFixture(t)
			f.a.Log = zerowrap.New(zerowrap.Config{Level: level, Format: "json", Output: &logs})
			f.planner.EXPECT().Check().Return(false, domain.ErrCapabilityMissing).Once()
			_, err := f.submit(t.Context())
			require.ErrorIs(t, err, domain.ErrCapabilityMissing)
			require.Contains(t, logs.String(), `"err":"*errors.errorString"`)
			require.Contains(t, logs.String(), `"err_class":"capability_missing"`)
			var sawDebugText, sawInfo bool
			for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
				var event map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &event))
				if event["level"] == "info" {
					sawInfo = true
					require.NotContains(t, event, "err_text")
				}
				if text, ok := event["err_text"]; ok {
					require.Equal(t, "debug", event["level"])
					require.Equal(t, domain.ErrCapabilityMissing.Error(), text)
					sawDebugText = true
				}
			}
			require.True(t, sawInfo)
			require.Equal(t, level == "debug", sawDebugText)
		})
	}
}

func TestTruncateRunes(t *testing.T) {
	require.Equal(t, "abc", truncateRunes("abc", 3))
	require.Equal(t, "ab…", truncateRunes("abc", 2))
	require.Equal(t, "éé…", truncateRunes("ééé", 2))
	require.Equal(t, "", truncateRunes("", 0))
}
