package domain_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func TestParseAction(t *testing.T) {
	maxText := strings.Repeat("é", 4096)
	maxSummary := strings.Repeat("é", domain.MaxSummaryRunes)
	for _, tc := range []struct {
		name string
		tool domain.ToolName
		args string
		want domain.Action
	}{
		{"type text", domain.ToolTypeText, `{"text":"a\nb\tc"}`, domain.Action{Tool: domain.ToolTypeText, Text: "a\nb\tc"}},
		{"maximum text", domain.ToolTypeText, `{"text":"` + maxText + `"}`, domain.Action{Tool: domain.ToolTypeText, Text: maxText}},
		{"press key", domain.ToolPressKey, `{"key":"Ctrl+Left"}`, domain.Action{Tool: domain.ToolPressKey, Key: "Ctrl+Left"}},
		{"read document", domain.ToolReadDocument, `{}`, domain.Action{Tool: domain.ToolReadDocument}},
		{"read document without args", domain.ToolReadDocument, "", domain.Action{Tool: domain.ToolReadDocument}},
		{"look", domain.ToolLook, `{}`, domain.Action{Tool: domain.ToolLook}},
		{"look without args", domain.ToolLook, "", domain.Action{Tool: domain.ToolLook}},
		{"finish", domain.ToolFinish, `{"summary":"Done."}`, domain.Action{Tool: domain.ToolFinish, Summary: "Done."}},
		{"maximum summary", domain.ToolFinish, `{"summary":"` + maxSummary + `"}`, domain.Action{Tool: domain.ToolFinish, Summary: maxSummary}},
		{"unknown tool", "spawn", `{}`, domain.Action{}},
		{"unknown field", domain.ToolTypeText, `{"text":"ok","extra":true}`, domain.Action{}},
		{"wrong field case", domain.ToolTypeText, `{"Text":"ok"}`, domain.Action{}},
		{"duplicate field", domain.ToolTypeText, `{"text":"one","text":"two"}`, domain.Action{}},
		{"bad JSON", domain.ToolTypeText, `{"text":"ok"`, domain.Action{}},
		{"trailing JSON", domain.ToolLook, `{} {}`, domain.Action{}},
		{"null args", domain.ToolLook, `null`, domain.Action{}},
		{"unexpected args", domain.ToolReadDocument, `{"text":"ok"}`, domain.Action{}},
		{"empty text", domain.ToolTypeText, `{"text":""}`, domain.Action{}},
		{"long text", domain.ToolTypeText, `{"text":"` + maxText + `é"}`, domain.Action{}},
		{"escape in text", domain.ToolTypeText, `{"text":"a\u001b"}`, domain.Action{}},
		{"escape key", domain.ToolPressKey, `{"key":"Escape"}`, domain.Action{}},
		{"super return key", domain.ToolPressKey, `{"key":"Super+Return"}`, domain.Action{}},
		{"empty summary", domain.ToolFinish, `{"summary":""}`, domain.Action{}},
		{"long summary", domain.ToolFinish, `{"summary":"` + maxSummary + `é"}`, domain.Action{}},
		{"control in summary", domain.ToolFinish, `{"summary":"Done\n"}`, domain.Action{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.ParseAction(domain.ToolCall{Name: string(tc.tool), Args: []byte(tc.args)})
			if tc.want.Tool == "" {
				require.ErrorIs(t, err, domain.ErrBadToolCall)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestTools(t *testing.T) {
	for _, tc := range []struct {
		vision bool
		want   []domain.ToolName
	}{
		{false, []domain.ToolName{domain.ToolTypeText, domain.ToolPressKey, domain.ToolReadDocument, domain.ToolFinish}},
		{true, []domain.ToolName{domain.ToolTypeText, domain.ToolPressKey, domain.ToolReadDocument, domain.ToolLook, domain.ToolFinish}},
	} {
		tools := domain.Tools(tc.vision)
		require.Len(t, tools, len(tc.want))
		for i, tool := range tools {
			require.Equal(t, tc.want[i], tool.Name)
			var schema struct {
				AdditionalProperties *bool `json:"additionalProperties"`
				Properties           struct {
					Key     struct{ Enum []string }
					Summary struct{ MaxLength int }
				}
			}
			require.NoError(t, json.Unmarshal(tool.Schema, &schema), "%s", tool.Name)
			require.NotNil(t, schema.AdditionalProperties, "%s", tool.Name)
			require.False(t, *schema.AdditionalProperties, "%s", tool.Name)
			if tool.Name == domain.ToolPressKey {
				require.Equal(t, domain.AllowedKeys[:], schema.Properties.Key.Enum)
			}
			if tool.Name == domain.ToolFinish {
				require.Equal(t, domain.MaxSummaryRunes, schema.Properties.Summary.MaxLength)
			}
		}
	}
	require.Zero(t, testing.AllocsPerRun(100, func() { _ = domain.Tools(true) }))
}
