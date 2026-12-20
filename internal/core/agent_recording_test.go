package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/domain"
	portsmocks "bnema.dev/nefervox/internal/mocks/ports"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestAgentSessionRecording(t *testing.T) {
	const gap = 5 * time.Minute
	const retention = 30 * 24 * time.Hour
	const id = "20261220-120000-abcdef"
	const secret = "private storage error"
	storageErr := errors.New(secret)
	for _, tt := range []struct {
		name      string
		runErr    error
		storeOp   string
		continued bool
		headless  bool
		step      time.Duration
	}{
		{name: "success"},
		{name: "headless success with distinct timestamps", headless: true, step: time.Second},
		{name: "tool error and continued", runErr: domain.ErrActionFailed, continued: true},
		{name: "guard stop", runErr: fmt.Errorf("private guard detail: %w", domain.ErrUserTakeover)},
		{name: "prune failure", storeOp: "prune"},
		{name: "open failure", storeOp: "open"},
		{name: "append failure", storeOp: "append"},
		{name: "close failure", storeOp: "close"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newAgentFixture(t)
				if !tt.headless {
					f.mode, f.set = domain.ModeDesktop, domain.DesktopTools()
				}
				f.a.Modes = map[domain.CommandMode]ports.Executors{f.mode: f.workspaces}
				store := portsmocks.NewMockSessionStore(t)
				f.a.Sessions, f.a.SessionGap, f.a.SessionRetention = store, gap, retention
				var logs bytes.Buffer
				f.a.Log = zerowrap.New(zerowrap.Config{Format: "json", Output: &logs, Level: "info"})
				const transcript = "\t private\ntranscript "
				const summary = "private summary"
				title := "private title"
				const image = "private image bytes"
				now := time.Now()
				advance := func() {
					if tt.step == 0 {
						return
					}
					done := make(chan struct{})
					time.AfterFunc(tt.step, func() { close(done) })
					<-done
				}
				errFor := func(op string) error {
					if tt.storeOp == op {
						return storageErr
					}
					return nil
				}
				prune := store.EXPECT().Prune(now, retention).Return(0, errFor("prune")).Once()
				open := store.EXPECT().Open(now, f.mode, gap).Once().NotBefore(prune)
				f.preflight()
				f.workspaces.EXPECT().Open(mock.Anything, true).Return(f.ws, nil).Once()
				closed := f.ws.EXPECT().Close().Return(nil).Once()
				f.ws.EXPECT().Lost().Return(nil).Once()
				f.ws.EXPECT().Vision().Return(true).Once()
				f.ws.EXPECT().Brief().Return("brief").Once()
				wantHistory := ""
				if tt.continued {
					wantHistory = "(earlier commands omitted)\n> user: previous request\n= previous answer"
				}
				f.planner.EXPECT().Begin(planMatches(transcript, "brief", true, f.set)).RunAndReturn(func(req domain.PlanRequest) ports.PlanConversation {
					require.Equal(t, wantHistory, req.History)
					return f.conv
				}).Once()
				look := domain.ToolCall{ID: "look", Name: "look", Args: []byte("{ \n" + strings.Repeat("\t", 510) + " }")}
				finish := domain.ToolCall{ID: "finish", Name: "finish", Args: []byte(`{"summary":"private summary","title":"private title"}`)}
				if tt.headless {
					title = ""
					finish.Args = []byte(`{"summary":"private summary"}`)
				}
				imageResult := domain.ToolResult{Text: "\t" + strings.Repeat("é", 510) + "\nprivate tail", Image: []byte(image), ImageRole: domain.ImageLook}
				f.ws.EXPECT().Run(mock.Anything, domain.Action{Tool: domain.ToolLook}).Return(imageResult, tt.runErr).Once()
				guard := errors.Is(tt.runErr, domain.ErrUserTakeover)
				f.turn(func(_ context.Context, act func(domain.ToolCall) domain.ToolResult) (int, error) {
					advance()
					got := act(look)
					require.Equal(t, tt.runErr != nil, got.IsError)
					if tt.runErr == nil {
						require.Equal(t, []byte(image), got.Image)
					}
					if guard {
						return 1, nil
					}
					advance()
					require.False(t, act(finish).IsError)
					return 2, nil
				})
				if !guard {
					f.ws.EXPECT().Keep(mock.Anything).RunAndReturn(func(context.Context) (string, error) { advance(); return "artifact", nil }).Once()
				}

				state, sessionID, appended := "new", id, 0
				if tt.storeOp == "open" {
					open.Return(nil, nil, storageErr)
					state, sessionID = "unavailable", ""
				} else {
					log := portsmocks.NewMockSessionLog(t)
					var prior []domain.SessionEvent
					if tt.continued {
						state = "continued"
						prior = []domain.SessionEvent{
							{Type: domain.SessionEventCommand, Text: strings.Repeat("x", 6000)},
							{Type: domain.SessionEventCommand, Text: "previous request"},
							{Type: domain.SessionEventFinish, Summary: "previous answer"},
						}
					}
					open.Return(log, prior, nil)
					log.EXPECT().ID().Return(id).Once()
					command := log.EXPECT().Append(domain.SessionEvent{Type: domain.SessionEventCommand, At: now, Mode: f.mode, Text: transcript}).Return(errFor("append")).Once().NotBefore(open)
					appended = 1
					if tt.storeOp == "append" {
						appended--
					}
					appendAfter := func(after *mock.Call, steps time.Duration, e domain.SessionEvent) *mock.Call {
						e.At, e.Mode = now.Add(steps*tt.step), f.mode
						appended++
						return log.EXPECT().Append(e).Return(nil).Once().NotBefore(after)
					}
					text := strings.Repeat("é", 500)
					if tt.runErr != nil {
						text = tt.runErr.Error()
					}
					last := appendAfter(command, 1, domain.SessionEvent{Type: domain.SessionEventTool, Tool: "look", Args: "{ }", Result: text, IsError: tt.runErr != nil})
					end := domain.SessionEvent{Type: domain.SessionEventFinish, Summary: summary}
					wantTitle := title
					if tt.headless {
						wantTitle = "private transcript"
					}
					endSteps := time.Duration(3)
					if guard {
						endSteps = 1
						end = domain.SessionEvent{Type: domain.SessionEventError, ErrClass: "user_takeover"}
						wantTitle = "private transcript"
					} else {
						last = appendAfter(last, 2, domain.SessionEvent{Type: domain.SessionEventTool, Tool: "finish", Args: string(finish.Args), Result: "ok"})
					}
					last = appendAfter(last, endSteps, end)
					last.NotBefore(closed)
					last = appendAfter(last, endSteps, domain.SessionEvent{Type: domain.SessionEventTitle, Title: wantTitle})
					log.EXPECT().Close().Return(errFor("close")).Once().NotBefore(last)
				}
				result, err := f.a.Submit(t.Context(), f.mode, transcript)
				if guard {
					require.ErrorIs(t, err, domain.ErrUserTakeover)
					require.Empty(t, result)
				} else {
					require.NoError(t, err)
					require.Equal(t, domain.CommandResult{Summary: summary, Title: title, Report: !tt.headless, Artifact: "artifact"}, result)
				}
				require.NotContains(t, logs.String(), "private")
				warnings, infos := 0, 0
				for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
					var entry map[string]any
					require.NoError(t, json.Unmarshal(line, &entry))
					require.NotEmpty(t, entry["component"])
					if entry["component"] != "sessions" {
						continue
					}
					switch entry["level"] {
					case "warn":
						warnings++
						require.Equal(t, tt.storeOp, entry["op"])
						require.Equal(t, "*errors.errorString", entry["err_class"])
					case "info":
						infos++
						require.Equal(t, sessionID, entry["session_id"])
						require.Equal(t, state, entry["state"])
						require.Equal(t, float64(appended), entry["events_appended"])
					}
				}
				wantWarnings := 0
				if tt.storeOp != "" {
					wantWarnings = 1
				}
				require.Equal(t, wantWarnings, warnings)
				require.Equal(t, 1, infos)
			})
		})
	}
}
