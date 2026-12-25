package llm

import "testing"

// Регрессия «Xiaomi 400 run death» (реальный ран bgtask-9242bc…): аргументы
// tool call, не являющиеся JSON-объектом, не должны попадать провайдеру как
// есть. Пустая строка и null раньше проходили парсинг без ошибки и в истории
// превращались в function.arguments ""/"null" — строгие шлюзы отвергали ВЕСЬ
// следующий запрос с 400 «Invalid request parameters».
func TestParseToolArguments(t *testing.T) {
	cases := []struct {
		raw      string
		wantWire string
		wantErr  bool
		wantKey  string // ключ в декодированных args для валидного объекта
	}{
		{`{"command":["ls"]}`, `{"command":["ls"]}`, false, "command"},
		{"", "{}", false, ""},
		{"null", "{}", false, ""},
		{"[]", "[]", true, ""},
		{`"just a string"`, `"just a string"`, true, ""},
		{"123", "123", true, ""},
		{"not json{{", "not json{{", true, ""},
	}
	for _, c := range cases {
		args, wire, argsErr := parseToolArguments(c.raw)
		if (argsErr != "") != c.wantErr {
			t.Errorf("parseToolArguments(%q): argsErr=%q, wantErr=%v", c.raw, argsErr, c.wantErr)
		}
		if wire != c.wantWire {
			t.Errorf("parseToolArguments(%q): wire=%q, want %q", c.raw, wire, c.wantWire)
		}
		if !c.wantErr {
			if args == nil {
				t.Errorf("parseToolArguments(%q): args nil for a valid call", c.raw)
			}
			if c.wantKey != "" && args[c.wantKey] == nil {
				t.Errorf("parseToolArguments(%q): key %q missing in %v", c.raw, c.wantKey, args)
			}
		}
	}
}

// Проводная санитария: история не должна нести провайдеру arguments, которые не
// являются JSON-объектом; валидные объекты уходят байт-в-байт (префиксы
// prompt-кэша не должны меняться).
func TestToRequestMessagesNeverSendsNonObjectArguments(t *testing.T) {
	msgs := []Message{{
		Role: "assistant",
		ToolCalls: []ToolCall{
			{ID: "c1", Name: "run_command", ArgsRaw: "null"},
			{ID: "c2", Name: "run_command", ArgsRaw: ""},
			{ID: "c3", Name: "run_command", ArgsRaw: "[]"},
			{ID: "c4", Name: "run_command", ArgsRaw: `{"command":["ls"]}`},
		},
	}}
	out := toRequestMessages(msgs)
	got := out[0].ToolCalls
	want := []string{"{}", "{}", "{}", `{"command":["ls"]}`}
	for i, w := range want {
		if got[i].Function.Arguments != w {
			t.Errorf("call %d: arguments=%q, want %q", i, got[i].Function.Arguments, w)
		}
	}
}
