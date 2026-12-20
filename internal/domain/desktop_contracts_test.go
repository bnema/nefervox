package domain

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestDesktopContractParsing(t *testing.T) {
	summary := strings.Repeat("é", 3998) + "\n界"
	title := strings.Repeat("界", 60)
	question := strings.Repeat("é", 300)
	finish := func(summary, title string) string {
		return fmt.Sprintf(`{"summary":%q,"title":%q}`, summary, title)
	}
	const id = "20261220-183000-0a1b2f"
	for _, tc := range []struct {
		name string
		tool ToolName
		args string
		want *Action
	}{
		{"finish at bounds", ToolFinish, finish(summary, title), &Action{Tool: ToolFinish, Summary: summary, Title: title}},
		{"finish reversed", ToolFinish, `{"title":"é","summary":"界"}`, &Action{Tool: ToolFinish, Title: "é", Summary: "界"}},
		{"summary too long", ToolFinish, finish(summary+"x", title), nil},
		{"title too long", ToolFinish, finish(summary, title+"x"), nil},
		{"empty title", ToolFinish, finish("Done", ""), nil},
		{"empty summary", ToolFinish, finish("", "Done"), nil},
		{"multiline title", ToolFinish, finish("Done", "one\ntwo"), nil},
		{"title line separator", ToolFinish, `{"summary":"Done","title":"one\u2028two"}`, nil},
		{"missing title", ToolFinish, `{"summary":"Done"}`, nil},
		{"missing summary", ToolFinish, `{"title":"Done"}`, nil},
		{"duplicate title", ToolFinish, `{"summary":"Done","title":"A","title":"B"}`, nil},
		{"finish extra", ToolFinish, `{"summary":"Done","title":"Done","extra":0}`, nil},
		{"zoom at bounds", ToolZoom, `{"x":0,"y":65535,"w":1,"h":65535}`, &Action{Tool: ToolZoom, Area: &Rect{Y: 65535, W: 1, H: 65535}}},
		{"zoom missing", ToolZoom, `{"x":0,"y":0,"w":1}`, nil},
		{"zoom zero width", ToolZoom, `{"x":0,"y":0,"w":0,"h":1}`, nil},
		{"zoom out of range", ToolZoom, `{"x":65536,"y":0,"w":1,"h":1}`, nil},
		{"zoom extra", ToolZoom, `{"x":0,"y":0,"w":1,"h":1,"label":"x"}`, nil},
		{"question at bound", ToolAskUser, fmt.Sprintf(`{"question":%q}`, question), &Action{Tool: ToolAskUser, Question: question}},
		{"question too long", ToolAskUser, fmt.Sprintf(`{"question":%q}`, question+"x"), nil},
		{"empty question", ToolAskUser, `{"question":""}`, nil},
		{"missing question", ToolAskUser, `{}`, nil},
		{"question extra", ToolAskUser, `{"question":"Proceed?","extra":0}`, nil},
		{"recent default", ToolRecentSessions, `{}`, &Action{Tool: ToolRecentSessions, Limit: 10}},
		{"recent min", ToolRecentSessions, `{"limit":1}`, &Action{Tool: ToolRecentSessions, Limit: 1}},
		{"recent max", ToolRecentSessions, `{"limit":20}`, &Action{Tool: ToolRecentSessions, Limit: 20}},
		{"recent below min", ToolRecentSessions, `{"limit":0}`, nil},
		{"recent over max", ToolRecentSessions, `{"limit":21}`, nil},
		{"recent noninteger", ToolRecentSessions, `{"limit":1.5}`, nil},
		{"recent extra", ToolRecentSessions, `{"limit":10,"extra":0}`, nil},
		{"read", ToolReadSession, `{"id":"` + id + `"}`, &Action{Tool: ToolReadSession, SessionID: id}},
		{"read format checked by P5", ToolReadSession, `{"id":"../x"}`, &Action{Tool: ToolReadSession, SessionID: "../x"}},
		{"read missing", ToolReadSession, `{}`, nil},
		{"read nonstring", ToolReadSession, `{"id":null}`, nil},
		{"read extra", ToolReadSession, `{"id":"` + id + `","extra":0}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DesktopTools().Parse(ToolCall{Name: string(tc.tool), Args: []byte(tc.args)})
			if tc.want == nil {
				if err != ErrBadToolCall {
					t.Fatalf("got error %v, want %v", err, ErrBadToolCall)
				}
			} else if err != nil || !reflect.DeepEqual(got, *tc.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, *tc.want)
			}
		})
	}
}

func TestDesktopSessionToolSpecs(t *testing.T) {
	for _, spec := range []ToolSpec{recentSessionsSpec, readSessionSpec} {
		t.Run(string(spec.Name), func(t *testing.T) {
			var schema struct {
				Type                 string
				AdditionalProperties *bool
			}
			if err := json.Unmarshal(spec.Schema, &schema); err != nil || schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Fatalf("invalid tool schema: %s (%v)", spec.Schema, err)
			}
			for _, hands := range []HandMode{HandsOff, HandsConfirm, HandsYolo} {
				for _, vision := range []bool{false, true} {
					found := false
					for _, offered := range DesktopToolsFor(hands).Specs(vision) {
						found = found || offered.Name == spec.Name
					}
					if !found {
						t.Fatalf("%s not advertised with hands=%v vision=%t", spec.Name, hands, vision)
					}
				}
			}
			for _, offered := range EditorTools().Specs(true) {
				if offered.Name == spec.Name {
					t.Fatalf("%s advertised in Headless", spec.Name)
				}
			}
		})
	}
}

func TestDesktopTextSchemaParserParity(t *testing.T) {
	for _, field := range []struct {
		spec      ToolSpec
		name      string
		multiline bool
	}{
		{textDesktopTools[4], "summary", true},
		{textDesktopTools[4], "title", false},
		{askUserSpec, "question", true},
		{readSessionSpec, "id", false},
	} {
		t.Run(field.name, func(t *testing.T) {
			var schema struct {
				Properties map[string]struct{ Pattern string }
			}
			if err := json.Unmarshal(field.spec.Schema, &schema); err != nil {
				t.Fatal(err)
			}
			pattern := schema.Properties[field.name].Pattern
			if pattern == "" {
				t.Fatal("missing schema pattern")
			}
			re := regexp.MustCompile(pattern)
			for _, tc := range []struct {
				text string
				want bool
			}{
				{"café", true},
				{"a\nb", field.multiline},
				{"a\u2028b", false},
				{"a\rb", false},
				{"a\x00b", false},
				{"a\tb", false},
				{"a\x7fb", false},
				{"a\u0085b", false},
			} {
				args := map[string]string{}
				if field.spec.Name == ToolFinish {
					args["summary"], args["title"] = "Done", "Completed"
				}
				args[field.name] = tc.text
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				_, err = parseDesktopAction(ToolCall{Name: string(field.spec.Name), Args: raw})
				if schemaOK, parserOK := re.MatchString(tc.text), err == nil; schemaOK != tc.want || parserOK != tc.want {
					t.Errorf("%q: schema accepted=%t, parser accepted=%t, want %t", tc.text, schemaOK, parserOK, tc.want)
				}
			}
		})
	}
}
