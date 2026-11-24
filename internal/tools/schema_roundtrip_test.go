package tools

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func jsonTagNames(v any) []string {
	var out []string
	rt := reflect.TypeOf(v)
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			out = append(out, tag)
		}
	}
	sort.Strings(out)
	return out
}

func schemaPropertyNames(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("schema: %v", err)
	}
	var out []string
	for k := range s.Properties {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Schema property names must match the json tags of the struct Execute decodes.
func TestSchemaPropertiesMatchInputStructs(t *testing.T) {
	cases := []struct {
		name   string
		schema json.RawMessage
		input  any
	}{
		{"shell", NewShellTool().Schema(), ShellInput{}},
		{"grep", NewGrepTool("").Schema(), GrepInput{}},
		{"patch", NewPatchTool("").Schema(), PatchInput{}},
		{"acp_send", NewACPSendTool().Schema(), acpSendInput{}},
		{"task_open", NewTaskOpenTool(nil, nil).Schema(), taskOpenInput{}},
		{"task_close", NewTaskCloseTool(nil).Schema(), taskCloseInput{}},
	}
	for _, tc := range cases {
		got, want := schemaPropertyNames(t, tc.schema), jsonTagNames(tc.input)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: schema properties %v != input struct tags %v", tc.name, got, want)
		}
	}
}
